package runner

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Proxy is an HTTP proxy on 127.0.0.1 that lets a run reach only allowed
// hosts. Under the outer sandbox it is the CLI's only way to the internet:
// HTTPS goes through CONNECT, plain HTTP is forwarded.
type Proxy struct {
	// Allow are host names; "*.example.com" matches subdomains, "*" any
	// host.
	Allow []string
	Logf  func(format string, args ...any)
	// Narrow, once it reports true, limits the proxy to NarrowAllow (0138:
	// a run that read untrusted content keeps only its model provider and
	// Agora).
	Narrow      func() bool
	NarrowAllow []string

	ln      net.Listener
	mu      sync.Mutex
	blocked map[string]bool
	wg      sync.WaitGroup
}

// Start listens on a free local port.
func (p *Proxy) Start() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p.ln = ln
	p.blocked = map[string]bool{}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.wg.Add(1)
			go func() { defer p.wg.Done(); p.serve(c) }()
		}
	}()
	return nil
}

// Port is the listening port.
func (p *Proxy) Port() int { return p.ln.Addr().(*net.TCPAddr).Port }

// URL is the proxy URL for HTTPS_PROXY.
func (p *Proxy) URL() string { return "http://" + p.ln.Addr().String() }

// Close stops the proxy and its connections.
func (p *Proxy) Close() {
	if p.ln != nil {
		p.ln.Close()
	}
}

// Blocked lists the hosts refused so far.
func (p *Proxy) Blocked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for h := range p.blocked {
		out = append(out, h)
	}
	return out
}

// Allowed reports whether host may be reached.
func (p *Proxy) Allowed(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	allow := p.Allow
	if p.Narrow != nil && p.Narrow() {
		allow = p.NarrowAllow
	}
	for _, a := range allow {
		a = strings.ToLower(a)
		switch {
		case a == "*" || a == host:
			return true
		case strings.HasPrefix(a, "*.") && (strings.HasSuffix(host, a[1:]) || host == a[2:]):
			return true
		}
	}
	return false
}

func (p *Proxy) refuse(host string) {
	p.mu.Lock()
	first := !p.blocked[host]
	p.blocked[host] = true
	p.mu.Unlock()
	if first && p.Logf != nil {
		p.Logf("blocked network access to %s (not on the run's allow list; see --allow-host)", host)
	}
}

func (p *Proxy) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	host := req.URL.Hostname()
	if req.Method == http.MethodConnect {
		host, _, _ = net.SplitHostPort(req.Host)
	}
	if !p.Allowed(host) {
		p.refuse(host)
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\nblocked by the Agora runner: "+host+" is not on this run's allow list\n")
		return
	}
	if req.Method == http.MethodConnect {
		up, err := net.DialTimeout("tcp", req.Host, 15*time.Second)
		if err != nil {
			_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
			return
		}
		defer up.Close()
		_ = c.SetDeadline(time.Time{})
		if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(up, br); closeWrite(up); done <- struct{}{} }()
		go func() { _, _ = io.Copy(c, up); closeWrite(c); done <- struct{}{} }()
		<-done
		<-done
		return
	}
	// Plain HTTP: forward one request.
	if req.URL.Scheme != "http" {
		_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
		return
	}
	req.RequestURI = ""
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	resp, err := http.DefaultTransport.RoundTrip(req.WithContext(ctx))
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
		return
	}
	defer resp.Body.Close()
	_ = c.SetDeadline(time.Time{})
	resp.Close = true
	_ = resp.Write(c)
}

func closeWrite(c net.Conn) {
	if t, ok := c.(*net.TCPConn); ok {
		_ = t.CloseWrite()
	}
}

// Provider hosts each CLI needs to reach its model and log in.
var providerHosts = map[string][]string{
	Claude:   {"api.anthropic.com", "*.anthropic.com", "claude.ai", "*.claude.ai", "claude.com", "*.claude.com"},
	Codex:    {"api.openai.com", "*.openai.com", "chatgpt.com", "*.chatgpt.com", "*.oaiusercontent.com"},
	OpenCode: {"opencode.ai", "*.opencode.ai", "models.dev", "openrouter.ai", "*.openrouter.ai", "api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com", "api.groq.com", "api.mistral.ai", "api.deepseek.com", "api.x.ai"},
}

// gitHosts let agents push and pull.
var gitHosts = []string{"github.com", "*.github.com", "*.githubusercontent.com", "gitlab.com", "*.gitlab.com", "bitbucket.org"}
