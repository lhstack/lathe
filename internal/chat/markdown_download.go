package chat

import (
	"context"
	"path/filepath"
	"strings"
	"unicode"

	"lathe/internal/fileops"
)

// PlanMarkdownDownload renders a session as a download without creating a workspace file.
func (s *Service) PlanMarkdownDownload(ctx context.Context, sessionID string) (fileops.Download, error) {
	title, markdown, err := s.exportMarkdown(ctx, sessionID)
	if err != nil {
		return fileops.Download{}, err
	}
	return fileops.TextDownload(markdownFilename(title), "text/markdown;charset=utf-8", markdown), nil
}

func markdownFilename(title string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '_'
		}
		return r
	}, title)
	// Leave room for the extension (and for the desktop download's temporary file).
	for i := range name {
		if i >= 180 {
			name = name[:i]
			break
		}
	}
	name = strings.TrimFunc(name, func(r rune) bool { return r == '.' || unicode.IsSpace(r) })
	if name == "" || !filepath.IsLocal(name+".md") {
		return "session.md"
	}
	return name + ".md"
}
