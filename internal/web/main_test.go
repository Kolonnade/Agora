package web

import (
	"context"
	"fmt"
	"os"
	"testing"

	krepisdb "github.com/Kolonnade/Krepis/testdb"

	"github.com/Kolonnade/Agora/internal/testdb"
)

// webDSN is this run's database: WEB_TEST_DATABASE_URL, or a database made
// for this run alone (0042), so concurrent runs don't reset each other's.
var webDSN, webDBErr = "", error(nil)

func TestMain(m *testing.M) {
	webDSN = os.Getenv("WEB_TEST_DATABASE_URL")
	var d *krepisdb.DB
	if webDSN == "" {
		var err error
		if d, err = testdb.Config.Create(context.Background(), "web"); err != nil {
			webDBErr = err
		} else {
			webDSN = d.URL
		}
	}
	code := m.Run()
	if err := d.Drop(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "dropping the test database:", err)
	}
	os.Exit(code)
}
