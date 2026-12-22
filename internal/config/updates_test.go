package config

import "testing"

func TestUpdateCheck(t *testing.T) {
	for _, tc := range []struct {
		set, insecure string
		want          bool
	}{{"", "", true}, {"on", "", true}, {"off", "", false}, {"false", "", false}, {"", "1", false}, {"on", "1", false}} {
		c, err := loadArtifactEnv(t, map[string]string{"UPDATE_CHECK": tc.set, "INSECURE": tc.insecure})
		if err != nil {
			t.Fatal(err)
		}
		if c.UpdateCheck != tc.want {
			t.Errorf("UPDATE_CHECK=%q INSECURE=%q: %v, want %v", tc.set, tc.insecure, c.UpdateCheck, tc.want)
		}
	}
	if _, err := loadArtifactEnv(t, map[string]string{"UPDATE_CHECK": "maybe"}); err == nil {
		t.Error("UPDATE_CHECK=maybe is accepted")
	}
}
