package token

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOptimizeTextEnforcesBudget(t *testing.T) {
	compressor := NewCodeCompressor()
	text := strings.Repeat("func example() { return value }\n\n\n", 500)
	for _, budget := range []int{1, 10, 100, 1000} {
		optimized := compressor.OptimizeText(text, budget, "medium")
		if got := compressor.EstimateTokens(optimized); got > budget {
			t.Fatalf("budget %d exceeded: %d tokens", budget, got)
		}
	}
	if got := compressor.OptimizeText(text, 0, "medium"); got != "" {
		t.Fatal("a zero budget must return nothing")
	}
}

func TestTruncationKeepsValidUTF8(t *testing.T) {
	compressor := NewCodeCompressor()
	text := strings.Repeat("héllo wörld 日本語 ", 200)
	truncated := compressor.TruncateToTokens(text, 7)
	if !utf8.ValidString(truncated) {
		t.Fatal("truncation split a multi-byte character")
	}
}

func TestCompressLevels(t *testing.T) {
	compressor := NewCodeCompressor()
	source := "#!/usr/bin/env python\n// ======\n// keep me\n\n\n\ncode()\n//go:build linux\n"
	medium := compressor.Compress(source, "medium")
	if strings.Contains(medium, "======") || !strings.Contains(medium, "keep me") || strings.Contains(medium, "\n\n\n") {
		t.Fatalf("medium compression: %q", medium)
	}
	high := compressor.Compress(source, "high")
	if strings.Contains(high, "keep me") {
		t.Fatalf("high compression must drop ordinary comments: %q", high)
	}
	if !strings.Contains(high, "#!/usr/bin/env python") || !strings.Contains(high, "//go:build linux") {
		t.Fatalf("directives must survive compression: %q", high)
	}
}

func TestOptimizeContextPrefersPriority(t *testing.T) {
	compressor := NewCodeCompressor()
	items := []ContextItem{
		{FilePath: "low", Content: strings.Repeat("x", 400), Priority: 1},
		{FilePath: "high", Content: strings.Repeat("y", 400), Priority: 9},
	}
	kept := compressor.OptimizeContext(items, 100)
	if len(kept) != 1 || kept[0].FilePath != "high" {
		t.Fatalf("expected only the high-priority item, got %+v", kept)
	}
}
