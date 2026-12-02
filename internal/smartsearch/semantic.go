package smartsearch

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

type CodeConcept struct {
	Name     string
	Keywords []string
	Patterns []string
	Category string
}

var Concepts = []CodeConcept{
	{
		Name:     "database",
		Keywords: []string{"db", "database", "sql", "query", "repository", "model", "schema", "migration", "table"},
		Patterns: []string{`.*Query$`, `.*Repository$`, `.*Model$`, `.*Service$`},
		Category: "data",
	},
	{
		Name:     "api",
		Keywords: []string{"api", "rest", "http", "endpoint", "route", "handler", "controller", "request", "response"},
		Patterns: []string{`.*Handler$`, `.*Controller$`, `.*Route$`, `.*Endpoint$`, `/api/`},
		Category: "web",
	},
	{
		Name:     "authentication",
		Keywords: []string{"auth", "login", "jwt", "oauth", "session", "token", "password", "credential", "permission"},
		Patterns: []string{`.*Auth.*`, `.*Middleware$`, `.*Guard$`},
		Category: "security",
	},
	{
		Name:     "testing",
		Keywords: []string{"test", "tests", "testing", "mock", "spec", "expect", "describe", "should", "unittest"},
		Patterns: []string{`.*_test\..*`, `.*\.test\..*`, `.*\.spec\..*`, `test_.*`},
		Category: "quality",
	},
	{
		Name:     "config",
		Keywords: []string{"config", "configuration", "setting", "settings", "env", "environment", "option", "flag"},
		Patterns: []string{`.*config\..*`, `.*\.env.*`, `settings.*`},
		Category: "infrastructure",
	},
	{
		Name:     "error_handling",
		Keywords: []string{"error", "exception", "catch", "throw", "raise", "fail", "failure"},
		Patterns: []string{`.*Error$`, `.*Exception$`},
		Category: "quality",
	},
	{
		Name:     "async",
		Keywords: []string{"async", "await", "promise", "future", "goroutine", "channel", "concurrent", "concurrency"},
		Patterns: []string{},
		Category: "performance",
	},
	{
		Name:     "crud",
		Keywords: []string{"create", "read", "update", "delete", "save", "fetch", "list", "put", "post", "patch"},
		Patterns: []string{`.*CRUD$`, `.*Resource$`},
		Category: "data",
	},
	{
		Name:     "validation",
		Keywords: []string{"validate", "validator", "validation", "schema", "check", "verify", "assert"},
		Patterns: []string{`.*Validator$`, `.*Validation$`},
		Category: "quality",
	},
	{
		Name:     "logging",
		Keywords: []string{"log", "logger", "logging", "debug", "info", "warn", "warning", "trace"},
		Patterns: []string{},
		Category: "infrastructure",
	},
	{
		Name:     "cache",
		Keywords: []string{"cache", "caching", "redis", "memcached", "store"},
		Patterns: []string{`.*Cache$`, `.*Store$`},
		Category: "performance",
	},
	{
		Name:     "message_queue",
		Keywords: []string{"queue", "message", "kafka", "rabbitmq", "pubsub", "event", "listener", "consumer", "producer"},
		Patterns: []string{`.*Queue$`, `.*Consumer$`, `.*Producer$`},
		Category: "integration",
	},
}

type SemanticSearch struct {
	concepts []CodeConcept
}

func NewSemanticSearch() *SemanticSearch {
	return &SemanticSearch{concepts: Concepts}
}

// DetectConcepts returns the concepts a file is about, strongest first. A
// keyword in the file path counts more than one in the content, and a concept
// needs at least two distinct content keywords (or a path match) so a single
// passing mention does not label the file.
func (s *SemanticSearch) DetectConcepts(filePath, content string) []string {
	pathWords := tokenSet(filePath)
	contentCounts := wordCounts(content)
	type scored struct {
		name  string
		score int
	}
	found := make([]scored, 0)
	for _, concept := range s.concepts {
		score := 0
		distinct := 0
		pathHit := false
		for _, keyword := range concept.Keywords {
			if keywordMatches(keyword, pathWords, filePath) {
				pathHit = true
				score += 10
			}
			if count := contentCounts[normalizeToken(strings.ToLower(keyword))]; count > 0 {
				distinct++
				if count > 10 {
					count = 10
				}
				score += count
			}
		}
		for _, pattern := range concept.Patterns {
			if ok, _ := regexp.MatchString(pattern, filePath); ok {
				pathHit = true
				score += 10
				break
			}
		}
		if pathHit || distinct >= 2 {
			found = append(found, scored{name: concept.Name, score: score})
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].score != found[j].score {
			return found[i].score > found[j].score
		}
		return found[i].name < found[j].name
	})
	detected := make([]string, len(found))
	for index, item := range found {
		detected[index] = item.name
	}
	return detected
}

func wordCounts(text string) map[string]int {
	counts := make(map[string]int)
	for _, word := range splitWords(text) {
		counts[word]++
	}
	return counts
}

func (s *SemanticSearch) SearchByConcept(query string) []string {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return []string{}
	}
	queryWords := meaningfulWords(query)
	type scored struct {
		name  string
		score int
	}
	scores := make([]scored, 0)

	for _, concept := range s.concepts {
		name := strings.ReplaceAll(concept.Name, "_", " ")
		score := 0
		switch {
		case query == concept.Name || query == name:
			score = 100
		case query == strings.Join(strings.Fields(name), " "):
			score = 95
		}

		conceptWords := tokenSet(name)
		for _, keyword := range concept.Keywords {
			if query == keyword {
				score = 95
			}
			for word := range tokenSet(keyword) {
				conceptWords[word] = true
			}
		}

		matched := 0
		for word := range queryWords {
			if conceptWords[word] {
				matched++
			}
		}
		if matched > 0 {
			wordScore := 40 + matched*10
			if matched == len(queryWords) {
				wordScore += 15
			}
			if wordScore > score {
				score = wordScore
			}
		}
		if score > 0 {
			scores = append(scores, scored{name: concept.Name, score: score})
		}
	}

	sort.Slice(scores, func(i, j int) bool {
		if scores[i].score != scores[j].score {
			return scores[i].score > scores[j].score
		}
		return scores[i].name < scores[j].name
	})
	results := make([]string, len(scores))
	for index := range scores {
		results[index] = scores[index].name
	}
	return results
}

func (s *SemanticSearch) GetKeywords(conceptName string) []string {
	for _, concept := range s.concepts {
		if concept.Name == conceptName {
			return append([]string(nil), concept.Keywords...)
		}
	}
	return []string{}
}

// QueryTerms expands matched concepts into concrete search terms. When no
// concept matches, it falls back to meaningful words from the query.
func (s *SemanticSearch) QueryTerms(query string, concepts []string) []string {
	seen := make(map[string]bool)
	terms := make([]string, 0)
	add := func(term string) {
		term = strings.ToLower(strings.TrimSpace(term))
		if len(term) < 2 || seen[term] {
			return
		}
		seen[term] = true
		terms = append(terms, term)
	}
	if len(concepts) == 0 {
		words := make([]string, 0, len(meaningfulWords(query)))
		for word := range meaningfulWords(query) {
			words = append(words, word)
		}
		sort.Strings(words)
		for _, word := range words {
			add(word)
		}
		return terms
	}
	for _, concept := range concepts {
		for _, keyword := range s.GetKeywords(concept) {
			add(keyword)
		}
	}
	return terms
}

func (s *SemanticSearch) GetRelatedConcepts(conceptName string) []string {
	for _, concept := range s.concepts {
		if concept.Name == conceptName {
			related := make([]string, 0)
			for _, candidate := range s.concepts {
				if candidate.Category == concept.Category && candidate.Name != concept.Name {
					related = append(related, candidate.Name)
				}
			}
			sort.Strings(related)
			return related
		}
	}
	return nil
}

func (s *SemanticSearch) GetCategory(conceptName string) string {
	for _, concept := range s.concepts {
		if concept.Name == conceptName {
			return concept.Category
		}
	}
	return ""
}

func keywordMatches(keyword string, words map[string]bool, original string) bool {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	if keyword == "" {
		return false
	}
	if !strings.ContainsAny(keyword, " -_") {
		if words[keyword] {
			return true
		}
		return false
	}
	padded := " " + strings.ToLower(original) + " "
	normalized := strings.NewReplacer("-", " ", "_", " ", "/", " ", ".", " ").Replace(padded)
	return strings.Contains(normalized, " "+strings.ReplaceAll(keyword, "-", " ")+" ")
}

func tokenSet(text string) map[string]bool {
	words := make(map[string]bool)
	for _, word := range splitWords(text) {
		words[word] = true
	}
	return words
}

var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "by": true, "code": true, "does": true, "file": true, "files": true,
	"find": true, "for": true, "from": true, "how": true, "in": true, "is": true,
	"it": true, "me": true, "of": true, "on": true, "or": true, "show": true,
	"that": true, "the": true, "this": true, "to": true, "was": true, "what": true,
	"when": true, "where": true, "which": true, "with": true, "work": true,
	"works": true, "working": true,
}

func meaningfulWords(text string) map[string]bool {
	all := tokenSet(text)
	meaningful := make(map[string]bool)
	for word := range all {
		if len(word) > 1 && !stopWords[word] {
			meaningful[word] = true
		}
	}
	if len(meaningful) == 0 {
		return all
	}
	return meaningful
}

func normalizeToken(word string) string {
	if len(word) > 4 && strings.HasSuffix(word, "ies") {
		return strings.TrimSuffix(word, "ies") + "y"
	}
	if len(word) > 3 && strings.HasSuffix(word, "s") &&
		!strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us") && !strings.HasSuffix(word, "is") {
		return strings.TrimSuffix(word, "s")
	}
	return word
}

func splitWords(text string) []string {
	runes := []rune(text)
	words := make([]string, 0)
	start := -1
	flush := func(end int) {
		if start >= 0 && end > start {
			words = append(words, normalizeToken(strings.ToLower(string(runes[start:end]))))
		}
		start = -1
	}
	for index, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(index)
			continue
		}
		if start < 0 {
			start = index
			continue
		}
		previous := runes[index-1]
		if unicode.IsLower(previous) && unicode.IsUpper(r) {
			flush(index)
			start = index
			continue
		}
		if index+1 < len(runes) && unicode.IsUpper(previous) && unicode.IsUpper(r) && unicode.IsLower(runes[index+1]) {
			flush(index)
			start = index
		}
	}
	flush(len(runes))
	return words
}
