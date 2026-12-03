package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

// ErrNoKey means no key is stored for the profile.
var ErrNoKey = errors.New("no key stored")

// KeyStore keeps one API key per profile.
type KeyStore interface {
	Get(profile string) (string, error)
	Set(profile, key string) error
	Delete(profile string) error
	Kind() string // "keychain" or "file"
}

// PlatformKeyStore is the Keychain on darwin and a file elsewhere.
// KOLO_KEYSTORE=file or KOLO_KEYSTORE=keychain overrides the choice.
func PlatformKeyStore(dir string) KeyStore {
	switch os.Getenv("KOLO_KEYSTORE") {
	case "file":
		return &FileKeys{Path: filepath.Join(dir, "credentials.json")}
	case "keychain":
		return &Keychain{}
	}
	if runtime.GOOS == "darwin" {
		return &Keychain{}
	}
	return &FileKeys{Path: filepath.Join(dir, "credentials.json")}
}

// FileKeys keeps keys in a 0600 JSON file.
type FileKeys struct {
	Path string
	mu   sync.Mutex
}

// Kind implements KeyStore.
func (f *FileKeys) Kind() string { return "file" }

func (f *FileKeys) load() (map[string]string, error) {
	m := map[string]string{}
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("config: %s is not valid JSON", f.Path)
	}
	return m, nil
}

func (f *FileKeys) save(m map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return writeFileAtomic(f.Path, append(b, '\n'))
}

// Get implements KeyStore.
func (f *FileKeys) Get(profile string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return "", err
	}
	k, ok := m[profile]
	if !ok || k == "" {
		return "", ErrNoKey
	}
	return k, nil
}

// Set implements KeyStore.
func (f *FileKeys) Set(profile, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	m[profile] = key
	return f.save(m)
}

// Delete implements KeyStore.
func (f *FileKeys) Delete(profile string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	if _, ok := m[profile]; !ok {
		return nil
	}
	delete(m, profile)
	return f.save(m)
}

// KeychainService is the Keychain item's service name; the account is the
// profile name.
const KeychainService = "kolo"

// Keychain keeps keys in the macOS login Keychain via /usr/bin/security.
type Keychain struct {
	// Service overrides KeychainService (for tests, and kolo-mcp).
	Service string
	// Check validates a value before it is stored (default ValidKey).
	Check func(string) error
}

// Kind implements KeyStore.
func (k *Keychain) Kind() string { return "keychain" }

func (k *Keychain) service() string {
	if k.Service != "" {
		return k.Service
	}
	return KeychainService
}

const securityBin = "/usr/bin/security"

// Get implements KeyStore.
func (k *Keychain) Get(profile string) (string, error) {
	if err := ValidProfile(profile); err != nil {
		return "", err
	}
	var out, errb bytes.Buffer
	cmd := exec.Command(securityBin, "find-generic-password", "-s", k.service(), "-a", profile, "-w")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && (ee.ExitCode() == 44 || strings.Contains(errb.String(), "could not be found")) {
			return "", ErrNoKey
		}
		return "", fmt.Errorf("keychain: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// Set implements KeyStore. The key is passed to security on stdin (its
// interactive mode), never on the command line where ps could see it.
func (k *Keychain) Set(profile, key string) error {
	if err := ValidProfile(profile); err != nil {
		return err
	}
	check := k.Check
	if check == nil {
		check = ValidKey
	}
	if err := check(key); err != nil {
		return err
	}
	line := fmt.Sprintf("add-generic-password -U -s %s -a %s -l %s -w %s\n", k.service(), profile, k.service()+"-"+profile, key)
	var errb bytes.Buffer
	cmd := exec.Command(securityBin, "-i")
	cmd.Stdin = strings.NewReader(line)
	cmd.Stdout, cmd.Stderr = &errb, &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("keychain: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	if strings.Contains(strings.ToLower(errb.String()), "error") {
		return fmt.Errorf("keychain: %s", strings.TrimSpace(errb.String()))
	}
	return nil
}

// Delete implements KeyStore.
func (k *Keychain) Delete(profile string) error {
	if err := ValidProfile(profile); err != nil {
		return err
	}
	var errb bytes.Buffer
	cmd := exec.Command(securityBin, "delete-generic-password", "-s", k.service(), "-a", profile)
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 44 {
			return nil
		}
		return fmt.Errorf("keychain: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	return nil
}

// MCPKeychainService holds the keys of connected MCP servers (0136),
// apart from Agora keys.
const MCPKeychainService = "kolo-mcp"

var bearerRE = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,1000}$`)

// ValidBearer checks the shape of an MCP server's bearer token (RFC 6750
// b64token, at least 8 characters).
func ValidBearer(k string) error {
	if !bearerRE.MatchString(k) {
		return errors.New("a bearer token is 8 to 1000 letters, digits and . _ ~ + / = -")
	}
	return nil
}

// MCPKeyStore keeps MCP servers' keys in mcp-keys.json (mode 0600) in
// kolo's config folder, which agents' sandboxes hide (0138). Not the login
// Keychain: Claude runs may read it to sign in, and a shell in one could
// ask the security tool for the key. A key an older kolo stored in the
// Keychain (service kolo-mcp) is moved to the file the first time it is
// read.
func MCPKeyStore(dir string) KeyStore {
	m := &mcpKeys{file: &FileKeys{Path: filepath.Join(dir, "mcp-keys.json")}}
	if runtime.GOOS == "darwin" && os.Getenv("KOLO_KEYSTORE") != "file" {
		m.old = &Keychain{Service: MCPKeychainService, Check: ValidBearer}
	}
	return m
}

// MCPKeysFile is where MCPKeyStore keeps keys (for the sandbox to hide).
func MCPKeysFile(dir string) string { return filepath.Join(dir, "mcp-keys.json") }

type mcpKeys struct {
	file *FileKeys
	old  KeyStore
}

func (m *mcpKeys) Kind() string { return "file" }

func (m *mcpKeys) Get(name string) (string, error) {
	k, err := m.file.Get(name)
	if !errors.Is(err, ErrNoKey) || m.old == nil {
		return k, err
	}
	k, err = m.old.Get(name)
	if err != nil {
		return "", err
	}
	if err := m.file.Set(name, k); err != nil {
		return "", err
	}
	_ = m.old.Delete(name)
	return k, nil
}

func (m *mcpKeys) Set(name, key string) error {
	if err := ValidBearer(key); err != nil {
		return err
	}
	if err := m.file.Set(name, key); err != nil {
		return err
	}
	if m.old != nil {
		_ = m.old.Delete(name)
	}
	return nil
}

func (m *mcpKeys) Delete(name string) error {
	if m.old != nil {
		_ = m.old.Delete(name)
	}
	return m.file.Delete(name)
}
