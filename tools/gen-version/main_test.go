package main

import (
	"strings"
	"testing"
)

func specWith(entries ...string) []byte {
	var b strings.Builder
	b.WriteString("components:\n  schemas:\n    Versions:\n      type: string\n      enum:\n")
	for _, e := range entries {
		b.WriteString("        - " + e + "\n")
	}
	b.WriteString("    Other:\n      type: string\n")
	return []byte(b.String())
}

func TestGenerateOneEntry(t *testing.T) {
	out, err := generate(specWith("2026-06-01.beta"), []byte("2026-06-01.beta\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `const DefaultAPIVersion = "2026-06-01.beta"`) {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestGenerateSeveralEntriesWritesThePin(t *testing.T) {
	// The pin is neither the newest, nor the first, nor free of a beta suffix.
	spec := specWith("2025-01-01", "2026-06-01.beta", "2027-01-01")
	out, err := generate(spec, []byte("2026-06-01.beta\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `const DefaultAPIVersion = "2026-06-01.beta"`) {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestGeneratePinNotInEnum(t *testing.T) {
	out, err := generate(specWith("2026-06-01.beta", "2027-01-01"), []byte("2025-01-01\n"))
	if err == nil {
		t.Fatal("expected an error")
	}
	if out != nil {
		t.Fatalf("expected no output, got:\n%s", out)
	}
	for _, want := range []string{"2025-01-01", "2026-06-01.beta", "2027-01-01"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestGenerateBadPinFile(t *testing.T) {
	spec := specWith("2026-06-01.beta", "2027-01-01")
	for name, pin := range map[string]string{
		"empty":       "",
		"blank":       "\n  \n",
		"two lines":   "2026-06-01.beta\n2027-01-01\n",
		"two on line": "2026-06-01.beta 2027-01-01\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := generate(spec, []byte(pin))
			if err == nil {
				t.Fatal("expected an error")
			}
			if out != nil {
				t.Fatalf("expected no output, got:\n%s", out)
			}
		})
	}
}

func TestGenerateNoEnum(t *testing.T) {
	if _, err := generate([]byte("openapi: 3.0.0\n"), []byte("2026-06-01.beta\n")); err == nil {
		t.Fatal("expected an error")
	}
}
