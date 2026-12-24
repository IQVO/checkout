// Agentic Standard v2 (AS-1): every MCP tool declares exactly one authority
// level (ADR 0012). A tool that forgets, or that mutates state while claiming
// a read level, fails the build.
package mcp_test

import (
	"fmt"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// authorityKey is the pinned tools/list _meta key (contracts G2).
const authorityKey = "com.warehouse/authority"

// authorityOf returns the level a tool declares and whether it is a valid
// level string (L1..L4). L4 is a valid LEVEL; authorityViolation forbids it
// for write tools in this context (no ADR grants it).
func authorityOf(tool *sdk.Tool) (string, bool) {
	level, ok := tool.Meta[authorityKey].(string)
	if !ok {
		return "", false
	}
	if level == "L1" || level == "L2" || level == "L3" || level == "L4" {
		return level, true
	}
	return level, false
}

// authorityViolation returns why tool breaks the authority rule, or "".
func authorityViolation(tool *sdk.Tool) string {
	level, ok := authorityOf(tool)
	if !ok {
		return fmt.Sprintf("must declare exactly one authority level L1..L4 in Meta[%q], got %v", authorityKey, tool.Meta[authorityKey])
	}
	readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	if !readOnly && level != "L3" {
		return fmt.Sprintf("has ReadOnlyHint=false so it must be L3 (L4 is forbidden here), got %s", level)
	}
	if readOnly && level != "L1" && level != "L2" {
		return fmt.Sprintf("is read-only so it must be L1 or L2, got %s", level)
	}
	return ""
}

// TestEveryAgentToolDeclaresAuthority (MCP half; the A2A half lives in the
// a2a package under the same name) lists EVERY registered tool over the real
// in-memory session and asserts: exactly one valid level per tool; every tool
// whose ReadOnlyHint is false is L3; every read-only tool is L1 or L2. This
// context's MCP surface is read-only (ADR 0005), so every tool is L1.
func TestEveryAgentToolDeclaresAuthority(t *testing.T) {
	res, err := seeded(t).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(res.Tools) == 0 {
		t.Fatal("no tools registered; the sensor is looking at nothing")
	}
	want := map[string]string{"get_checkout_session": "L1"}
	seen := map[string]bool{}
	for _, tool := range res.Tools {
		if v := authorityViolation(tool); v != "" {
			t.Errorf("tool %q %s", tool.Name, v)
		}
		wantLevel, known := want[tool.Name]
		if !known {
			t.Errorf("unexpected tool %q on the registry", tool.Name)
			continue
		}
		if level, _ := authorityOf(tool); level != wantLevel {
			t.Errorf("tool %q authority = %q, want %q", tool.Name, level, wantLevel)
		}
		seen[tool.Name] = true
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("tool %q missing from the registry", name)
		}
	}
}

// TestToolAuthoritySensorFailsOnBadTools proves the sensor can fail.
func TestToolAuthoritySensorFailsOnBadTools(t *testing.T) {
	read := &sdk.ToolAnnotations{ReadOnlyHint: true}
	write := &sdk.ToolAnnotations{ReadOnlyHint: false}
	cases := []struct {
		name string
		tool *sdk.Tool
		bad  bool
	}{
		{"read L1", &sdk.Tool{Annotations: read, Meta: sdk.Meta{authorityKey: "L1"}}, false},
		{"read L2", &sdk.Tool{Annotations: read, Meta: sdk.Meta{authorityKey: "L2"}}, false},
		{"write L3", &sdk.Tool{Annotations: write, Meta: sdk.Meta{authorityKey: "L3"}}, false},
		{"missing", &sdk.Tool{Annotations: read}, true},
		{"not a string", &sdk.Tool{Annotations: read, Meta: sdk.Meta{authorityKey: 1}}, true},
		{"unknown level", &sdk.Tool{Annotations: read, Meta: sdk.Meta{authorityKey: "L5"}}, true},
		{"write L4", &sdk.Tool{Annotations: write, Meta: sdk.Meta{authorityKey: "L4"}}, true},
		{"write L1", &sdk.Tool{Annotations: write, Meta: sdk.Meta{authorityKey: "L1"}}, true},
		{"no annotations L1", &sdk.Tool{Meta: sdk.Meta{authorityKey: "L1"}}, true},
		{"read L3", &sdk.Tool{Annotations: read, Meta: sdk.Meta{authorityKey: "L3"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := authorityViolation(tc.tool) != ""; got != tc.bad {
				t.Fatalf("violation=%v, want %v", got, tc.bad)
			}
		})
	}
}
