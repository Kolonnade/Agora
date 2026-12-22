package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/Kolonnade/Klimax/update"
)

// kolo asks its server for the sums and builds at the paths Agora serves.
func TestUpdateSource(t *testing.T) {
	asset := "kolo-" + runtime.GOOS + "-" + runtime.GOARCH
	want := strings.Repeat("ab", 32)
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Write([]byte(want + "  " + asset + "\n"))
	}))
	defer srv.Close()
	for _, base := range []string{srv.URL, srv.URL + "/", srv.URL + "/sub"} {
		st, err := update.Check(context.Background(), updateSource(srv.Client(), base))
		if err != nil {
			t.Fatal(err)
		}
		if st.Want != want || st.Current() || st.URL != strings.TrimSuffix(base, "/")+"/downloads/"+asset {
			t.Errorf("%s: %+v", base, st)
		}
	}
	if got := strings.Join(paths, " "); got != "/downloads/SHA256SUMS /downloads/SHA256SUMS /sub/downloads/SHA256SUMS" {
		t.Errorf("asked for %s", got)
	}

	for env, ok := range map[string]bool{"": false, "0": false, "true": false, "1": true} {
		t.Setenv("KOLO_ALLOW_HTTP", env)
		if src := updateSource(nil, "http://agora.example"); src.AllowHTTP != ok {
			t.Errorf("KOLO_ALLOW_HTTP=%q: plain http allowed: %v", env, src.AllowHTTP)
		}
	}
	t.Setenv("KOLO_ALLOW_HTTP", "")
	if _, err := update.Check(context.Background(), updateSource(nil, "http://agora.example")); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Errorf("err %v", err)
	}
}
