package skycloak

import (
	"os"
	"strings"
	"testing"
)

// TestDefaultAPIVersionMatchesPin fails when version.gen.go has drifted from
// the pin file; run `make generate` to bring it back in line.
func TestDefaultAPIVersionMatchesPin(t *testing.T) {
	data, err := os.ReadFile("../apiclient/api-version.pin")
	if err != nil {
		t.Fatal(err)
	}
	pin := strings.TrimSpace(string(data))
	if pin == "" {
		t.Fatal("the pin file is empty")
	}
	if DefaultAPIVersion != pin {
		t.Fatalf("DefaultAPIVersion is %q but the pin file names %q; run `make generate`", DefaultAPIVersion, pin)
	}
}
