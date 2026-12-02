package token

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

type TokenOptimizer struct {
	mu       sync.RWMutex
	seenHash map[string]bool
	dedup    bool
}

func NewTokenOptimizer(enableDedup bool) *TokenOptimizer {
	return &TokenOptimizer{
		seenHash: make(map[string]bool),
		dedup:    enableDedup,
	}
}

func (t *TokenOptimizer) Deduplicate(content string) (string, bool) {
	if !t.dedup {
		return content, false
	}
	hash := hashContent(content)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seenHash[hash] {
		return "", true
	}
	t.seenHash[hash] = true
	return content, false
}

func (t *TokenOptimizer) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seenHash = make(map[string]bool)
}

func hashContent(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

type CodeCompressor struct{}

func NewCodeCompressor() *CodeCompressor {
	return &CodeCompressor{}
}

// Compress removes low-value whitespace while preserving code structure.
// Supported levels are low, medium, and high.
func (c *CodeCompressor) Compress(content string, level string) string {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		level = "medium"
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	result := make([]string, 0, len(lines))
	previousBlank := false

	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if !previousBlank {
				result = append(result, "")
				previousBlank = true
			}
			continue
		}
		previousBlank = false

		if level == "high" && isRemovableComment(trimmed) {
			continue
		}
		if level != "low" && isDecorativeComment(trimmed) {
			continue
		}
		result = append(result, line)
	}

	for len(result) > 0 && result[len(result)-1] == "" {
		result = result[:len(result)-1]
	}
	return strings.Join(result, "\n")
}

func (c *CodeCompressor) EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	// This is deliberately deterministic and conservative enough for budgeting.
	// Actual model tokenizers vary; the tool reports estimates, not exact counts.
	return (utf8.RuneCountInString(text) + 3) / 4
}

func (c *CodeCompressor) OptimizeContext(items []ContextItem, maxTokens int) []ContextItem {
	if maxTokens <= 0 {
		return []ContextItem{}
	}
	ordered := append([]ContextItem(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Priority > ordered[j].Priority
	})

	result := make([]ContextItem, 0, len(ordered))
	currentTokens := 0
	for _, item := range ordered {
		itemTokens := c.EstimateTokens(item.Content)
		if itemTokens == 0 {
			result = append(result, item)
			continue
		}
		if itemTokens > maxTokens || currentTokens+itemTokens > maxTokens {
			continue
		}
		currentTokens += itemTokens
		result = append(result, item)
	}
	return result
}

// OptimizeText compresses text and enforces the requested token budget.
func (c *CodeCompressor) OptimizeText(content string, maxTokens int, level string) string {
	optimized := c.Compress(content, level)
	return c.TruncateToTokens(optimized, maxTokens)
}

// TruncateToTokens returns a UTF-8-safe prefix that fits within maxTokens.
func (c *CodeCompressor) TruncateToTokens(content string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	if c.EstimateTokens(content) <= maxTokens {
		return content
	}

	maxRunes := maxTokens * 4
	runes := []rune(content)
	if maxRunes >= len(runes) {
		return content
	}
	truncated := string(runes[:maxRunes])

	// Prefer a line boundary when it does not discard an excessive amount of
	// useful context.
	if newline := strings.LastIndex(truncated, "\n"); newline >= maxRunes*3/4 {
		truncated = truncated[:newline]
	}
	return truncated
}

type ContextItem struct {
	FilePath string
	Content  string
	Type     string
	Priority int
}

func isRemovableComment(trimmed string) bool {
	if strings.HasPrefix(trimmed, "#!") ||
		strings.HasPrefix(trimmed, "//go:") ||
		strings.HasPrefix(trimmed, "//line ") ||
		strings.HasPrefix(trimmed, "# -") ||
		strings.HasPrefix(trimmed, "# coding:") ||
		strings.HasPrefix(trimmed, "//export ") ||
		strings.HasPrefix(trimmed, "#[") {
		return false
	}
	return strings.HasPrefix(trimmed, "//") ||
		strings.HasPrefix(trimmed, "#") ||
		strings.HasPrefix(trimmed, "/*") ||
		strings.HasPrefix(trimmed, "*") ||
		strings.HasPrefix(trimmed, "*/")
}

func isDecorativeComment(trimmed string) bool {
	if !isRemovableComment(trimmed) {
		return false
	}
	return strings.Contains(trimmed, "=====") ||
		strings.Contains(trimmed, "-----") ||
		strings.Contains(trimmed, "*****") ||
		strings.TrimSpace(strings.Trim(trimmed, "/#*=-_ ")) == ""
}
