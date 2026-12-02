package smartsearch

import (
	"regexp"
	"sort"
	"strings"
)

type Pattern struct {
	Name        string
	Description string
	Regex       *regexp.Regexp
	Severity    string // "info", "warning", "suggestion"
	Category    string
}

var (
	errorAssignmentRegex = regexp.MustCompile(`(?i)\b(err|error)\w*\s*:?=`)
	resourceOpenRegex    = regexp.MustCompile(`(?i)\b(os\.(Open|OpenFile|Create)|sql\.Open|net\.Dial|http\.Get)\s*\(`)
	assignmentVarRegex   = regexp.MustCompile(`(?i)([a-z_][a-z0-9_]*)\s*,\s*[a-z_][a-z0-9_]*\s*:?=\s*`)
)

var Patterns = []*Pattern{
	{
		Name:        "HardcodedSecret",
		Description: "Potential hardcoded secret or API key detected",
		Regex:       regexp.MustCompile(`(?i)(api[_-]?key|secret|password|token|auth)[^\n]{0,30}['"]?\s*[=:]\s*['"][a-zA-Z0-9_\-]{20,}`),
		Severity:    "warning",
		Category:    "security",
	},
	{
		Name:        "TODO",
		Description: "TODO comment found - work in progress",
		Regex:       regexp.MustCompile(`(?i)\b(todo|fixme|hack|xxx)\b`),
		Severity:    "info",
		Category:    "quality",
	},
	{
		Name:        "ConsoleLog",
		Description: "Console log statement found - remove in production",
		Regex:       regexp.MustCompile(`(?i)\b(console\.(log|debug|info|warn|error)|println|fmt\.Print[a-z]*)\b`),
		Severity:    "suggestion",
		Category:    "quality",
	},
	{
		Name:        "EmptyCatch",
		Description: "Empty catch block - errors are being swallowed",
		Regex:       regexp.MustCompile(`(?i)(catch\s*\([^)]*\)\s*\{\s*\}|except\s*:\s*pass)`),
		Severity:    "warning",
		Category:    "quality",
	},
	{
		Name:        "LongFunction",
		Description: "Function is very long (>100 lines) - consider splitting",
		Regex:       nil,
		Severity:    "suggestion",
		Category:    "maintainability",
	},
	{
		Name:        "NestedCallbacks",
		Description: "Deeply nested callbacks - consider refactoring",
		Regex:       nil,
		Severity:    "suggestion",
		Category:    "maintainability",
	},
	{
		Name:        "SQLInjection",
		Description: "Potential SQL injection vulnerability",
		Regex:       regexp.MustCompile(`(?i)(execute|query|exec)\s*\(\s*['"]\s*\+.*(request|params|post|get)`),
		Severity:    "warning",
		Category:    "security",
	},
	{
		Name:        "ErrorNotReturned",
		Description: "Error is assigned but not checked or returned nearby",
		Regex:       nil,
		Severity:    "warning",
		Category:    "quality",
	},
	{
		Name:        "UnclosedResource",
		Description: "Resource is opened without a nearby Close call",
		Regex:       nil,
		Severity:    "suggestion",
		Category:    "quality",
	},
	{
		Name:        "MagicNumber",
		Description: "Magic number found - use a named constant",
		Regex:       regexp.MustCompile(`\b([0-9]{3,}|0x[0-9A-Fa-f]{3,})\b`),
		Severity:    "suggestion",
		Category:    "style",
	},
}

type PatternDetector struct {
	patterns []*Pattern
}

func NewPatternDetector() *PatternDetector {
	return &PatternDetector{patterns: Patterns}
}

type PatternMatch struct {
	Pattern  string
	Line     int
	Content  string
	Severity string
	Category string
}

func (d *PatternDetector) AnalyzeFile(content string) []PatternMatch {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	matches := make([]PatternMatch, 0)

	for i, line := range lines {
		lineNumber := i + 1
		trimmed := strings.TrimSpace(line)
		for _, pattern := range d.patterns {
			if pattern.Regex == nil || !pattern.Regex.MatchString(line) {
				continue
			}
			matches = append(matches, PatternMatch{
				Pattern:  pattern.Name,
				Line:     lineNumber,
				Content:  trimmed,
				Severity: pattern.Severity,
				Category: pattern.Category,
			})
		}

		if isErrorNotHandledNearby(lines, i) {
			matches = append(matches, PatternMatch{
				Pattern:  "ErrorNotReturned",
				Line:     lineNumber,
				Content:  trimmed,
				Severity: "warning",
				Category: "quality",
			})
		}
		if isUnclosedResource(lines, i) {
			matches = append(matches, PatternMatch{
				Pattern:  "UnclosedResource",
				Line:     lineNumber,
				Content:  trimmed,
				Severity: "suggestion",
				Category: "quality",
			})
		}
		if len(line) > 200 && !strings.HasPrefix(trimmed, "//") && !strings.HasPrefix(trimmed, "#") {
			matches = append(matches, PatternMatch{
				Pattern:  "LongLine",
				Line:     lineNumber,
				Content:  "Line exceeds 200 characters",
				Severity: "suggestion",
				Category: "style",
			})
		}
	}

	for line, length := range d.countFunctionLengths(content) {
		if length > 100 {
			matches = append(matches, PatternMatch{
				Pattern:  "LongFunction",
				Line:     line,
				Content:  "Function has more than 100 lines, consider splitting",
				Severity: "suggestion",
				Category: "maintainability",
			})
		}
	}

	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Line != matches[j].Line {
			return matches[i].Line < matches[j].Line
		}
		return matches[i].Pattern < matches[j].Pattern
	})
	return matches
}

func (d *PatternDetector) countFunctionLengths(content string) map[int]int {
	lengths := make(map[int]int)
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	for index := 0; index < len(lines); {
		trimmed := strings.TrimSpace(lines[index])
		if isPythonFunction(trimmed) {
			baseIndent := indentation(lines[index])
			end := index + 1
			for end < len(lines) {
				candidate := strings.TrimSpace(lines[end])
				if candidate != "" && !strings.HasPrefix(candidate, "#") && indentation(lines[end]) <= baseIndent {
					break
				}
				end++
			}
			lengths[index+1] = end - index
			index = end
			continue
		}
		if !isBraceFunction(trimmed) {
			index++
			continue
		}

		depth := 0
		seenBrace := false
		end := index
		for end < len(lines) {
			open, close := braceDelta(lines[end])
			if open > 0 {
				seenBrace = true
			}
			depth += open - close
			if seenBrace && depth <= 0 {
				break
			}
			end++
		}
		if end >= len(lines) {
			end = len(lines) - 1
		}
		lengths[index+1] = end - index + 1
		index = end + 1
	}
	return lengths
}

func (d *PatternDetector) GetSecurityIssues(matches []PatternMatch) []PatternMatch {
	security := make([]PatternMatch, 0)
	for _, match := range matches {
		if match.Category == "security" {
			security = append(security, match)
		}
	}
	return security
}

func (d *PatternDetector) GetQualityIssues(matches []PatternMatch) []PatternMatch {
	quality := make([]PatternMatch, 0)
	for _, match := range matches {
		if match.Category == "quality" {
			quality = append(quality, match)
		}
	}
	return quality
}

func isErrorNotHandledNearby(lines []string, index int) bool {
	line := strings.TrimSpace(lines[index])
	if !errorAssignmentRegex.MatchString(line) || strings.HasPrefix(line, "//") ||
		strings.HasPrefix(line, "#") || strings.HasPrefix(line, "if ") ||
		strings.Contains(line, "; err != nil") || strings.Contains(line, "; err == nil") {
		return false
	}
	end := index + 6
	if end > len(lines) {
		end = len(lines)
	}
	for _, following := range lines[index+1 : end] {
		trimmed := strings.TrimSpace(following)
		if strings.Contains(trimmed, "err != nil") || strings.Contains(trimmed, "err == nil") ||
			strings.Contains(trimmed, "if err") || strings.Contains(trimmed, "return err") ||
			strings.Contains(trimmed, "errors.Is(err") || strings.Contains(trimmed, "errors.As(err") {
			return false
		}
	}
	return true
}

func isUnclosedResource(lines []string, index int) bool {
	line := strings.TrimSpace(lines[index])
	if !resourceOpenRegex.MatchString(line) || strings.Contains(line, "defer ") {
		return false
	}
	variable := ""
	if match := assignmentVarRegex.FindStringSubmatch(line); len(match) > 1 {
		variable = match[1]
	}
	end := index + 12
	if end > len(lines) {
		end = len(lines)
	}
	for _, following := range lines[index+1 : end] {
		trimmed := strings.TrimSpace(following)
		if variable != "" && strings.Contains(trimmed, variable+".Close(") {
			return false
		}
		if strings.Contains(trimmed, "defer ") && strings.Contains(trimmed, ".Close(") {
			return false
		}
	}
	return true
}

func isPythonFunction(trimmed string) bool {
	return strings.HasPrefix(trimmed, "def ") || strings.HasPrefix(trimmed, "async def ")
}

func isBraceFunction(trimmed string) bool {
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "*") {
		return false
	}
	if strings.HasPrefix(trimmed, "func ") || strings.HasPrefix(trimmed, "function ") ||
		strings.HasPrefix(trimmed, "fn ") || strings.HasPrefix(trimmed, "async function ") ||
		strings.HasPrefix(trimmed, "export function ") || strings.HasPrefix(trimmed, "export async function ") {
		return true
	}
	return (strings.HasPrefix(trimmed, "public ") || strings.HasPrefix(trimmed, "private ") ||
		strings.HasPrefix(trimmed, "protected ")) && strings.Contains(trimmed, "(")
}

func indentation(line string) int {
	return len(line) - len(strings.TrimLeft(line, " \t"))
}

func braceDelta(line string) (int, int) {
	line = stripStringsAndComment(line)
	return strings.Count(line, "{"), strings.Count(line, "}")
}

func stripStringsAndComment(line string) string {
	var result strings.Builder
	var quote byte
	escaped := false
	for index := 0; index < len(line); index++ {
		char := line[index]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if char == '\\' {
				escaped = true
				continue
			}
			if char == quote {
				quote = 0
			}
			continue
		}
		if char == '/' && index+1 < len(line) && line[index+1] == '/' {
			break
		}
		if char == '#' {
			break
		}
		if char == '"' || char == '\'' || char == '`' {
			quote = char
			continue
		}
		result.WriteByte(char)
	}
	return result.String()
}
