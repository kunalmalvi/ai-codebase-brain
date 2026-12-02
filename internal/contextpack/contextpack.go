// Package contextpack assembles the most relevant code for a task into a
// single, token-budgeted block of text that an AI assistant can read in one
// call.
package contextpack

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
	"github.com/kunalmalvi/ai-codebase-brain/internal/indexer"
)

const (
	DefaultBudget   = 8000
	MaxBudget       = 100000
	DefaultMaxFiles = 12
	// fileOverhead approximates the tokens spent on a file's header and fence.
	fileOverhead   = 25
	excerptRadius  = 12
	maxOutlineSyms = 60
	minExcerpt     = 150
)

// Request describes the task to assemble context for.
type Request struct {
	Task string
	// Anchor is an optional file the task is centered on. It is always
	// included first, and its imports and importers are boosted.
	Anchor     string
	Budget     int
	MaxFiles   int
	ExtraTerms []indexer.WeightedTerm
}

// Mode says how much of a file was included.
type Mode string

const (
	ModeFull    Mode = "full"
	ModeExcerpt Mode = "excerpt"
	ModeOutline Mode = "outline"
)

// Entry is one file in the assembled context.
type Entry struct {
	Path   string
	Reason string
	Mode   Mode
	Tokens int
	Body   string
	Lang   string
}

// Result is the assembled context.
type Result struct {
	Task      string
	Budget    int
	Used      int
	Entries   []Entry
	Omitted   []string
	Candidate int
}

type candidate struct {
	file   graph.FileSnapshot
	score  float64
	reason string
	hit    indexer.SearchResult
}

// Build ranks files for the task and packs them into the budget: full
// content for the best matches while it fits, focused excerpts around the
// matching lines when a file is too large, and symbol outlines after that.
func Build(idx *indexer.Indexer, req Request) (Result, error) {
	budget := req.Budget
	if budget <= 0 {
		budget = DefaultBudget
	}
	if budget > MaxBudget {
		budget = MaxBudget
	}
	maxFiles := req.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	result := Result{Task: req.Task, Budget: budget}

	candidates, err := rank(idx, req, maxFiles*3)
	if err != nil {
		return result, err
	}
	result.Candidate = len(candidates)

	remaining := budget
	// One large file's excerpts may not crowd out every other file.
	excerptCap := budget * 2 / 5
	if excerptCap < minExcerpt*2 {
		excerptCap = minExcerpt * 2
	}
	for _, item := range candidates {
		if len(result.Entries) >= maxFiles {
			result.Omitted = append(result.Omitted, item.file.Path)
			continue
		}
		entry, ok := pack(item, remaining, excerptCap)
		if !ok {
			result.Omitted = append(result.Omitted, item.file.Path)
			continue
		}
		remaining -= entry.Tokens + fileOverhead
		result.Used += entry.Tokens + fileOverhead
		result.Entries = append(result.Entries, entry)
	}
	return result, nil
}

func rank(idx *indexer.Indexer, req Request, limit int) ([]candidate, error) {
	hits := []indexer.SearchResult{}
	if strings.TrimSpace(req.Task) != "" {
		hits = idx.Search(indexer.SearchOptions{
			Query:      req.Task,
			Limit:      limit,
			ExtraTerms: req.ExtraTerms,
			MaxLines:   6,
		})
	}
	byPath := make(map[string]*candidate)
	order := make([]string, 0)
	top := 1.0
	if len(hits) > 0 && hits[0].Score > 0 {
		top = hits[0].Score
	}
	add := func(rel string, score float64, reason string, hit *indexer.SearchResult) {
		if existing, ok := byPath[rel]; ok {
			existing.score += score
			if hit != nil && existing.hit.FilePath == "" {
				existing.hit = *hit
			}
			if !strings.Contains(existing.reason, reason) {
				existing.reason += "; " + reason
			}
			return
		}
		file, ok := idx.GetFileInfo(rel)
		if !ok {
			return
		}
		item := &candidate{file: file, score: score, reason: reason}
		if hit != nil {
			item.hit = *hit
		}
		byPath[rel] = item
		order = append(order, rel)
	}
	for index := range hits {
		hit := hits[index]
		add(hit.FilePath, hit.Score, "matches "+strings.Join(limitTerms(hit.Terms, 4), ", "), &hit)
	}

	if strings.TrimSpace(req.Anchor) != "" {
		anchor, err := idx.ResolvePath(req.Anchor)
		if err != nil {
			return nil, err
		}
		if _, ok := idx.GetFileInfo(anchor); !ok {
			return nil, fmt.Errorf("anchor file is not indexed: %s", req.Anchor)
		}
		add(anchor, top*3+10, "anchor file", nil)
		for _, related := range idx.GetRelated(anchor, 1, "both") {
			reason := "imported by the anchor file"
			if related.Type == "dependent" {
				reason = "imports the anchor file"
			}
			add(related.FilePath, top*0.6, reason, nil)
		}
	}

	candidates := make([]candidate, 0, len(order))
	for _, rel := range order {
		candidates = append(candidates, *byPath[rel])
	}
	sort.SliceStable(candidates, func(a, b int) bool {
		if candidates[a].score != candidates[b].score {
			return candidates[a].score > candidates[b].score
		}
		return candidates[a].file.Path < candidates[b].file.Path
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates, nil
}

func pack(item candidate, remaining, excerptCap int) (Entry, bool) {
	entry := Entry{Path: item.file.Path, Reason: item.reason, Lang: fenceLanguage(item.file.Path)}
	available := remaining - fileOverhead
	if available <= 0 {
		return entry, false
	}
	content := strings.TrimRight(item.file.Content, "\n")
	if tokens := indexer.EstimateTokens(content); tokens <= available {
		entry.Mode, entry.Body, entry.Tokens = ModeFull, content, tokens
		return entry, true
	}
	excerptBudget := available
	if excerptBudget > excerptCap {
		excerptBudget = excerptCap
	}
	if excerptBudget >= minExcerpt && len(item.hit.Lines) > 0 {
		if excerpt := buildExcerpt(content, item.hit.Lines, excerptBudget); excerpt != "" {
			entry.Mode, entry.Body, entry.Tokens = ModeExcerpt, excerpt, indexer.EstimateTokens(excerpt)
			return entry, true
		}
	}
	outline := buildOutline(item.file)
	if tokens := indexer.EstimateTokens(outline); outline != "" && tokens <= available {
		entry.Mode, entry.Body, entry.Tokens = ModeOutline, outline, tokens
		return entry, true
	}
	return entry, false
}

// buildExcerpt keeps windows of lines around each match, merging overlaps,
// and stops before exceeding the budget.
func buildExcerpt(content string, matches []indexer.LineMatch, budget int) string {
	lines := strings.Split(content, "\n")
	type window struct{ start, end int }
	windows := make([]window, 0, len(matches))
	for _, match := range matches {
		start := match.Line - 1 - excerptRadius
		end := match.Line - 1 + excerptRadius
		if start < 0 {
			start = 0
		}
		if end >= len(lines) {
			end = len(lines) - 1
		}
		windows = append(windows, window{start, end})
	}
	sort.Slice(windows, func(a, b int) bool { return windows[a].start < windows[b].start })
	merged := make([]window, 0, len(windows))
	for _, current := range windows {
		if len(merged) > 0 && current.start <= merged[len(merged)-1].end+1 {
			if current.end > merged[len(merged)-1].end {
				merged[len(merged)-1].end = current.end
			}
			continue
		}
		merged = append(merged, current)
	}

	var out strings.Builder
	used := 0
	for _, current := range merged {
		var block strings.Builder
		fmt.Fprintf(&block, "// ... lines %d-%d\n", current.start+1, current.end+1)
		for index := current.start; index <= current.end; index++ {
			block.WriteString(lines[index])
			block.WriteByte('\n')
		}
		tokens := indexer.EstimateTokens(block.String())
		if used+tokens > budget {
			break
		}
		out.WriteString(block.String())
		used += tokens
	}
	return strings.TrimRight(out.String(), "\n")
}

func buildOutline(file graph.FileSnapshot) string {
	if len(file.Symbols) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("// outline (file too large to include)\n")
	for index, symbol := range file.Symbols {
		if index >= maxOutlineSyms {
			fmt.Fprintf(&out, "// ... %d more symbols\n", len(file.Symbols)-maxOutlineSyms)
			break
		}
		fmt.Fprintf(&out, "// line %d: %s %s\n", symbol.Location.Line, symbol.Type, symbol.Name)
	}
	return strings.TrimRight(out.String(), "\n")
}

// Render formats the result as Markdown.
func Render(result Result) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Context for: %s\n\n", result.Task)
	if len(result.Entries) == 0 {
		out.WriteString("No relevant indexed files were found. Try different keywords or pass an anchor file_path.\n")
		return out.String()
	}
	counts := map[Mode]int{}
	for _, entry := range result.Entries {
		counts[entry.Mode]++
	}
	fmt.Fprintf(&out, "~%d of %d tokens used: %d full, %d excerpts, %d outlines",
		result.Used, result.Budget, counts[ModeFull], counts[ModeExcerpt], counts[ModeOutline])
	if len(result.Omitted) > 0 {
		fmt.Fprintf(&out, "; %d more candidates omitted", len(result.Omitted))
	}
	out.WriteString(".\n\n")
	for index, entry := range result.Entries {
		fmt.Fprintf(&out, "%d. %s (%s, ~%d tokens) - %s\n", index+1, entry.Path, entry.Mode, entry.Tokens, entry.Reason)
	}
	if len(result.Omitted) > 0 {
		shown := result.Omitted
		if len(shown) > 10 {
			shown = shown[:10]
		}
		fmt.Fprintf(&out, "\nAlso relevant (not included): %s\n", strings.Join(shown, ", "))
	}
	for _, entry := range result.Entries {
		fmt.Fprintf(&out, "\n## %s\n\n```%s\n%s\n```\n", entry.Path, entry.Lang, entry.Body)
	}
	return out.String()
}

func limitTerms(terms []string, max int) []string {
	if len(terms) > max {
		return terms[:max]
	}
	return terms
}

func fenceLanguage(filePath string) string {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".go":
		return "go"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".jsx":
		return "jsx"
	case ".ts", ".mts", ".cts":
		return "typescript"
	case ".tsx":
		return "tsx"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	default:
		return ""
	}
}
