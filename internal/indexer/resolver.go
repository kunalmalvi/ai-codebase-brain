package indexer

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
)

// importResolver maps raw import strings to indexed files in the project.
type importResolver struct {
	root       string
	modulePath string
	files      map[string]struct{}
	dirs       map[string][]string
}

func newImportResolver(root string, files []graph.FileSnapshot) *importResolver {
	resolver := &importResolver{
		root:  root,
		files: make(map[string]struct{}, len(files)),
		dirs:  make(map[string][]string),
	}
	for _, file := range files {
		resolver.files[file.Path] = struct{}{}
		dir := path.Dir(file.Path)
		resolver.dirs[dir] = append(resolver.dirs[dir], file.Path)
	}
	for dir := range resolver.dirs {
		sort.Strings(resolver.dirs[dir])
	}
	if data, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "module" {
				resolver.modulePath = fields[1]
				break
			}
		}
	}
	return resolver
}

func (r *importResolver) resolve(from, language string, imports []string) []string {
	resolved := make(map[string]bool)
	for _, imported := range imports {
		for _, candidate := range r.resolveOne(from, language, imported) {
			if candidate != from {
				resolved[candidate] = true
			}
		}
	}
	result := make([]string, 0, len(resolved))
	for candidate := range resolved {
		result = append(result, candidate)
	}
	sort.Strings(result)
	return result
}

func (r *importResolver) resolveOne(from, language, imported string) []string {
	imported = strings.TrimSpace(imported)
	if imported == "" {
		return nil
	}
	switch language {
	case "go":
		if r.modulePath != "" && (imported == r.modulePath || strings.HasPrefix(imported, r.modulePath+"/")) {
			dir := strings.TrimPrefix(strings.TrimPrefix(imported, r.modulePath), "/")
			// Importers never see another package's _test.go files.
			files := make([]string, 0)
			for _, file := range r.filesInDir(dir, ".go") {
				if !strings.HasSuffix(file, "_test.go") {
					files = append(files, file)
				}
			}
			return files
		}
	case "js", "ts":
		if strings.HasPrefix(imported, ".") {
			return r.candidates(path.Join(path.Dir(from), imported))
		}
		if strings.HasPrefix(imported, "@/") {
			return r.candidates(path.Join("src", strings.TrimPrefix(imported, "@/")))
		}
	case "py":
		if strings.HasPrefix(imported, ".") {
			level := len(imported) - len(strings.TrimLeft(imported, "."))
			baseDir := path.Dir(from)
			for level > 1 {
				baseDir = path.Dir(baseDir)
				level--
			}
			remainder := strings.TrimLeft(imported, ".")
			remainder = strings.ReplaceAll(remainder, ".", "/")
			if remainder == "" {
				return nil
			}
			return r.candidates(path.Join(baseDir, remainder))
		}
		return r.candidates(strings.ReplaceAll(imported, ".", "/"))
	case "rs":
		switch {
		case strings.HasPrefix(imported, "crate::"):
			remainder := strings.ReplaceAll(strings.TrimPrefix(imported, "crate::"), "::", "/")
			parts := strings.Split(remainder, "/")
			candidates := make([]string, 0)
			for length := len(parts); length > 0; length-- {
				base := path.Join("src", strings.Join(parts[:length], "/"))
				candidates = append(candidates, r.candidates(base)...)
				candidates = append(candidates, r.candidates(path.Join(base, "mod"))...)
			}
			return candidates
		case strings.HasPrefix(imported, "self::"):
			remainder := strings.ReplaceAll(strings.TrimPrefix(imported, "self::"), "::", "/")
			return r.candidates(path.Join(path.Dir(from), remainder))
		case strings.HasPrefix(imported, "super::"):
			remainder := strings.ReplaceAll(strings.TrimPrefix(imported, "super::"), "::", "/")
			return r.candidates(path.Join(path.Dir(path.Dir(from)), remainder))
		case strings.HasPrefix(imported, "mod:"):
			name := strings.TrimPrefix(imported, "mod:")
			base := path.Join(path.Dir(from), name)
			return append(r.candidates(base), r.candidates(path.Join(base, "mod"))...)
		}
	}
	return nil
}

func (r *importResolver) candidates(base string) []string {
	base = path.Clean(strings.TrimPrefix(base, "/"))
	if base == "." || strings.HasPrefix(base, "../") {
		return nil
	}
	if _, ok := r.files[base]; ok {
		return []string{base}
	}
	extensions := []string{".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".py", ".rs"}
	for _, ext := range extensions {
		candidate := base + ext
		if _, ok := r.files[candidate]; ok {
			return []string{candidate}
		}
	}
	for _, ext := range extensions {
		candidate := path.Join(base, "index"+ext)
		if _, ok := r.files[candidate]; ok {
			return []string{candidate}
		}
	}
	return r.filesInDir(base, "")
}

func (r *importResolver) filesInDir(dir, extension string) []string {
	files := r.dirs[path.Clean(dir)]
	if extension == "" {
		return append([]string(nil), files...)
	}
	result := make([]string, 0)
	for _, file := range files {
		if strings.HasSuffix(file, extension) {
			result = append(result, file)
		}
	}
	return result
}
