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

func (s *SemanticSearch) DetectConcepts(filePath, content string) []string {
	pathWords := tokenSet(filePath)
	contentWords := tokenSet(content)
	detected := make([]string, 0)
	for _, concept := range s.concepts {
		matched := false
		for _, keyword := range concept.Keywords {
			if keywordMatches(keyword, pathWords, filePath) || keywordMatches(keyword, contentWords, content) {
				matched = true
				break
			}
		}
		if !matched {
			for _, pattern := range concept.Patterns {
				if ok, _ := regexp.MatchString(pattern, filePath); ok {
					matched = true
					break
				}
			}
		}
		if matched {
			detected = append(detected, concept.Name)
		}
	}
	sort.Strings(detected)
	return detected
}

func (s *SemanticSearch) SearchByConcept(query string) []string {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return []string{}
	}
	queryWords := tokenSet(query)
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
		case tokenContainsAll(queryWords, tokenSet(name)):
			score = 90
		}
		for _, keyword := range concept.Keywords {
			keywordWords := tokenSet(keyword)
			switch {
			case query == keyword:
				if score < 95 {
					score = 95
				}
			case tokenContainsAll(queryWords, keywordWords):
				if score < 80 {
					score = 80
				}
			case len(query) >= 4 && strings.HasPrefix(keyword, query):
				if score < 60 {
					score = 60
				}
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

func tokenContainsAll(needles, haystack map[string]bool) bool {
	if len(needles) == 0 {
		return false
	}
	for word := range needles {
		if !haystack[word] {
			return false
		}
	}
	return true
}

func splitWords(text string) []string {
	runes := []rune(text)
	words := make([]string, 0)
	start := -1
	flush := func(end int) {
		if start >= 0 && end > start {
			words = append(words, strings.ToLower(string(runes[start:end])))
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
