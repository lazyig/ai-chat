package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDotEnv(t *testing.T) {
	got, err := ParseDotEnv("# comment\n\nA=1\nexport B = two \nC=\"quoted # not comment\"\nD='single'\nE=val # trailing\r\nF=\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "B": "two", "C": "quoted # not comment", "D": "single", "E": "val", "F": ""}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if _, err := ParseDotEnv("NOEQUALS\n"); err == nil {
		t.Error("expected error for line without =")
	}
}

func TestLoadDotEnvDoesNotOverride(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	if err := os.WriteFile(p, []byte("AICHAT_TEST_A=fromfile\nAICHAT_TEST_B=fromfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AICHAT_TEST_A", "fromenv")
	os.Unsetenv("AICHAT_TEST_B")
	t.Cleanup(func() { os.Unsetenv("AICHAT_TEST_B") })
	if err := LoadDotEnv(p); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("AICHAT_TEST_A") != "fromenv" || os.Getenv("AICHAT_TEST_B") != "fromfile" {
		t.Fatalf("A=%q B=%q", os.Getenv("AICHAT_TEST_A"), os.Getenv("AICHAT_TEST_B"))
	}
	if err := LoadDotEnv(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("missing file should be ignored: %v", err)
	}
}
