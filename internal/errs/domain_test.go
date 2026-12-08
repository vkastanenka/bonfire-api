package errs

import "testing"

func TestDomain(t *testing.T) {
	original := getDomain()
	t.Cleanup(func() { SetDomain(original) })

	SetDomain("api.bonfire.test")
	if got := getDomain(); got != "api.bonfire.test" {
		t.Errorf("getDomain() = %q, want api.bonfire.test", got)
	}

	SetDomain("")
	if got := getDomain(); got != defaultDomain {
		t.Errorf("getDomain() = %q, want %q", got, defaultDomain)
	}
}
