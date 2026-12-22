package config

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/Kolonnade/Klimax/secrets"
)

// A key an older kolo kept in the Keychain moves to the file (0138).
func TestMCPKeysMoveOutOfTheKeychain(t *testing.T) {
	dir := t.TempDir()
	old := &secrets.File{Path: filepath.Join(dir, "old.json")} // stands in for the Keychain
	_ = old.Set("mcp-mail", "mb_OldKey12345")
	m := mcpKeyStore(dir, old)
	if k, err := m.Get("mcp-mail"); err != nil || k != "mb_OldKey12345" {
		t.Fatalf("get %q %v", k, err)
	}
	if _, err := old.Get("mcp-mail"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("old copy kept: %v", err)
	}
	if k, _ := (&secrets.File{Path: MCPKeysFile(dir)}).Get("mcp-mail"); k != "mb_OldKey12345" {
		t.Fatalf("file %q", k)
	}
	if err := m.Set("mcp-mail", "bad key"); err == nil {
		t.Fatal("bad key stored")
	}
}
