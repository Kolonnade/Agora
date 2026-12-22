// Package testdb says where Agora's tests make their private databases: one
// per run, dropped afterwards. The work is done by Krepis's testdb package.
package testdb

import "github.com/Kolonnade/Krepis/testdb"

// Config names each run's database agora_test_<label>_<pid>_<unix>_<random>
// on the server in AGORA_TEST_DATABASE_URL (URL form), by default
// postgres:///agora_test?host=/tmp.
var Config = testdb.Config{
	Prefix:     "agora_test_",
	Env:        "AGORA_TEST_DATABASE_URL",
	DefaultURL: "postgres:///agora_test?host=/tmp",
}
