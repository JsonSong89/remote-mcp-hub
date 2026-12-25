package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateUUIDToken(t *testing.T) {
	valid := []string{
		"550e8400-e29b-41d4-a716-446655440000",
		"12345678",
		"abc_DEF-0123",
		strings.Repeat("a", MaxUUIDLen),
	}
	for _, v := range valid {
		if err := ValidateUUIDToken(v); err != nil {
			t.Errorf("expected valid token %q, got err: %v", v, err)
		}
	}

	invalid := []string{
		"",
		"short",
		"1234567",
		"has space123",
		"has/slash123",
		"has?query123",
		strings.Repeat("a", MaxUUIDLen+1),
	}
	for _, v := range invalid {
		if err := ValidateUUIDToken(v); err == nil {
			t.Errorf("expected invalid token %q to fail", v)
		}
	}
}

func TestMaskAndDisplayLabel(t *testing.T) {
	if got := MaskUUID("550e8400-e29b-41d4-a716-446655449f2a"); got != "****9f2a" {
		t.Fatalf("unexpected mask: %q", got)
	}
	if got := MaskUUID("abc"); got != "****" {
		t.Fatalf("unexpected short mask: %q", got)
	}

	label, custom := ComputeDisplayLabel("  WinServer-2012  ", "550e8400-e29b-41d4-a716-446655449f2a")
	if !custom || label != "WinServer-2012" {
		t.Fatalf("expected custom label, got %q custom=%v", label, custom)
	}

	label, custom = ComputeDisplayLabel("   ", "550e8400-e29b-41d4-a716-446655449f2a")
	if custom || label != "****9f2a" {
		t.Fatalf("expected masked fallback, got %q custom=%v", label, custom)
	}
}

func TestValidateToolSpecs(t *testing.T) {
	validSchema := json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`)
	if err := ValidateToolSpecs([]ToolSpec{{
		Name:        "exec_command",
		Description: "run command",
		InputSchema: validSchema,
	}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Empty tools
	if err := ValidateToolSpecs(nil); err == nil {
		t.Fatal("expected error for empty tools")
	}

	// Duplicate tool
	if err := ValidateToolSpecs([]ToolSpec{
		{Name: "foo", InputSchema: validSchema},
		{Name: "foo", InputSchema: validSchema},
	}); err == nil {
		t.Fatal("expected error for duplicate tool")
	}

	// Invalid tool name
	if err := ValidateToolSpecs([]ToolSpec{
		{Name: "BadName", InputSchema: validSchema},
	}); err == nil {
		t.Fatal("expected error for uppercase tool name")
	}

	// Non-object schema
	if err := ValidateToolSpecs([]ToolSpec{
		{Name: "foo", InputSchema: json.RawMessage(`{"type":"string"}`)},
	}); err == nil {
		t.Fatal("expected error for non-object schema")
	}
}
