package config

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/Kolonnade/Klimax/secrets"
)

// The Keychain services kolo's items are stored under. The account is the
// profile's name, or runner.MCPKeyAccount for an MCP server (0136). People's
// keys are in there: changing one loses them.
const (
	keychainService    = "kolo"
	mcpKeychainService = "kolo-mcp"
)

// keyStore keeps one API key per profile: in the Keychain on darwin and in
// credentials.json elsewhere. KOLO_KEYSTORE=file or KOLO_KEYSTORE=keychain
// overrides the choice; any other value leaves it to the system.
func keyStore(dir string) (secrets.Store, error) {
	backend := secrets.Backend(os.Getenv("KOLO_KEYSTORE"))
	if backend != secrets.FileBackend && backend != secrets.KeychainBackend {
		backend = secrets.Auto
	}
	return secrets.Open(secrets.Options{
		Service: keychainService,
		Path:    filepath.Join(dir, "credentials.json"),
		Backend: backend,
		Check:   ValidKey,
	})
}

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
func MCPKeyStore(dir string) secrets.Store { return mcpKeyStore(dir, oldMCPKeys()) }

func mcpKeyStore(dir string, old secrets.Store) secrets.Store {
	file := &secrets.File{Path: MCPKeysFile(dir), Check: ValidBearer}
	if old == nil {
		return file
	}
	return secrets.Migrate(file, old)
}

// oldMCPKeys is where an older kolo kept MCP servers' keys, or nil when
// they can't be there.
func oldMCPKeys() secrets.Store {
	if runtime.GOOS != "darwin" || os.Getenv("KOLO_KEYSTORE") == "file" {
		return nil
	}
	return &secrets.Keychain{Service: mcpKeychainService, Check: ValidBearer}
}

// MCPKeysFile is where MCPKeyStore keeps keys (for the sandbox to hide).
func MCPKeysFile(dir string) string { return filepath.Join(dir, "mcp-keys.json") }
