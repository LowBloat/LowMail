package updater

import "testing"

func TestNewer(t *testing.T) {
	// Each version is newer than the ones before it.
	order := []string{"0.3.0", "0.3.10", "0.4.0-alpha", "0.4.0-alpha.1", "0.4.0-alpha.beta", "0.4.0-beta.2", "0.4.0-beta.11", "0.4.0-rc.1", "0.4.0", "0.10.0", "1.0.0"}
	for i, a := range order {
		for j, b := range order {
			if got := newer(a, b); got != (i > j) {
				t.Errorf("newer(%s, %s) = %v", a, b, got)
			}
		}
	}
	if !newer("v0.4.0+build.7", "0.3.0") || newer("0.4.0+build.7", "0.4.0") {
		t.Error("prefix or build metadata")
	}
	for _, s := range []string{"", "dev", "1", "1.2", "1.2.3.4", "1.2.x", "1.2.-3", "1.2.3-", "1.2.3-/../x", "1.2.3 ", "99999999999.0.0"} {
		if newer(s, "0.0.1") || newer("1.0.0", s) {
			t.Errorf("%q compared", s)
		}
	}
}
