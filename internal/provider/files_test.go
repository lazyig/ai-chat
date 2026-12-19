package provider

import "testing"

func TestAccount(t *testing.T) {
	if a := Account("k"); len(a) != 16 || a == Account("k2") || Account("") != "" {
		t.Fatalf("Account %q", a)
	}
}
