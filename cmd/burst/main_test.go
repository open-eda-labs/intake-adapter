package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/open-eda-labs/intake-adapter/internal/burstgen"
)

func TestUsageDoesNotLeakSecret(t *testing.T) {
	t.Setenv("INTAKE_SECRET", "SEGREDO-XYZ")
	var c burstgen.Config
	var secret string
	fs := newFlags(&c, &secret)
	var out bytes.Buffer
	fs.SetOutput(&out)
	fs.PrintDefaults()
	if strings.Contains(out.String(), "SEGREDO-XYZ") {
		t.Errorf("uso expõe o segredo:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "-secret") {
		t.Errorf("uso sem -secret:\n%s", out.String())
	}
}
