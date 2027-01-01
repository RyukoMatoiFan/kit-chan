package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type recentFile struct {
	path     string
	modified time.Time
	moved    bool
	size     int64
}

func matchesRecent(a fsArguments, path string, modified, now time.Time) bool {
	return recentMatches(a, compileNames(a.Query, now), path, modified, now)
}
func recentMatches(a fsArguments, filter nameFilter, path string, modified, now time.Time) bool {
	switch a.Date {
	case "today":
		if modified.Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())) {
			return false
		}
	case "week":
		if modified.Before(now.AddDate(0, 0, -7)) {
			return false
		}
	case "", "any":
	default:
		return false
	}
	name := strings.ToLower(filepath.Base(path))
	ext := filepath.Ext(name)
	switch a.Type {
	case "documents":
		if !strings.Contains(" .docx .doc .pdf .txt .md .xlsx .rtf .odt ", " "+ext+" ") {
			return false
		}
	case "photos":
		if !strings.Contains(" .jpg .jpeg .png .webp .heic .bmp ", " "+ext+" ") {
			return false
		}
	case "pdf":
		if ext != ".pdf" {
			return false
		}
	case "":
	default:
		return false
	}
	ok, _ := filter.match(name, modified)
	return ok
}

func findRecentFiles(ctx context.Context, e *undoEngine, a fsArguments, recent string, now time.Time) ([]recentFile, bool, error) {
	return findRecentWithOpen(ctx, e, a, recent, now, os.Open)
}
func findRecentWithOpen(ctx context.Context, e *undoEngine, a fsArguments, recent string, now time.Time, openDir func(string) (*os.File, error)) ([]recentFile, bool, error) {
	coverage := SearchCoverage{}
	files, err := scanRecent(ctx, e, a, now, openDir, &coverage)
	return files, coverage.Complete, err
}

func scanRecent(ctx context.Context, e *undoEngine, a fsArguments, now time.Time, openDir func(string) (*os.File, error), coverage *SearchCoverage) ([]recentFile, error) {
	*coverage = SearchCoverage{Complete: true}
	filter := compileNames(a.Query, now)
	p := e.view().Policy.resolved()
	moved := map[string]bool{}
	found := map[string]recentFile{}
	add := func(path string) {
		key := strings.ToLower(path)
		if path == "" || found[key].path != "" {
			return
		}
		pin, err := a.pinLeaf(p, path)
		if err != nil {
			if p.allowed(path) {
				coverage.skip(displayLogicalPath(p, filepath.Dir(path)), "inaccessible")
			}
			return
		}
		defer pin.close()
		st, err := os.Stat(path)
		if err != nil {
			coverage.skip(displayLogicalPath(p, filepath.Dir(path)), "stat")
			return
		}
		if st.Mode().IsRegular() && recentMatches(a, filter, path, st.ModTime(), now) {
			found[key] = recentFile{path, st.ModTime(), moved[key], st.Size()}
		}
	}
	queue := append(append([]string{}, p.KnownFolders...), p.AllowedFolders...)
	queue = append(queue, p.SessionFolders...)
	if a.Largest {
		queue = []string{resolveUserPath(p, "Downloads")}
	} else if p.UndoRoot != "" && !a.quick {
		txs, _ := e.ListRecent(64)
		for _, tx := range txs {
			for _, op := range tx.Ops {
				if op.Kind == opMoveRename {
					moved[strings.ToLower(op.DstPath)] = true
				}
			}
		}
	}
	seen := map[string]bool{}
	budget := a.searchBudget
	if budget <= 0 {
		budget = maxSearchEntries
	}

	for len(queue) > 0 && budget > 0 && ctx.Err() == nil {
		dir := queue[0]
		queue = queue[1:]
		k := strings.ToLower(dir)
		if seen[k] {
			continue
		}
		seen[k] = true
		pin, err := p.pinUser(dir, opRead, false)
		if err != nil {
			coverage.skip(displayLogicalPath(p, dir), "inaccessible")
			continue
		}
		if f, err := openDir(dir); err != nil {
			coverage.skip(displayLogicalPath(p, dir), "open")
		} else {
			entries, readErr := f.ReadDir(budget + 1)
			if len(entries) > budget {
				coverage.limit()
				entries = entries[:budget]
			}
			if readErr != nil && readErr != io.EOF {
				coverage.skip(displayLogicalPath(p, dir), "read")
			}
			f.Close()
			for _, ent := range entries {
				if ctx.Err() != nil {
					break
				}
				budget--
				if a.hooks.skip(ent, func(modified time.Time) bool { return !recentMatches(a, filter, ent.Name(), modified, now) }) {
					continue
				}
				path := filepath.Join(dir, ent.Name())
				if ent.IsDir() {
					queue = append(queue, path)
				} else {
					add(path)
				}
			}
		}
		pin.close()
	}
	if len(queue) > 0 || ctx.Err() != nil {
		coverage.limit()
	}
	var files, fallback []recentFile
	for _, f := range found {
		if _, direct := filter.match(filepath.Base(f.path), f.modified); direct {
			files = append(files, f)
		} else {
			fallback = append(fallback, f)
		}
	}
	if len(files) == 0 {
		files = fallback
	}
	if len(files) > 20 {
		coverage.limit()
	}
	sort.Slice(files, func(i, j int) bool {
		if a.Largest && files[i].size != files[j].size {
			return files[i].size > files[j].size
		}
		if files[i].modified.Equal(files[j].modified) {
			return files[i].path < files[j].path
		}
		return files[i].modified.After(files[j].modified)
	})
	return files[:min(20, len(files))], ctx.Err()
}

func recentResult(ctx context.Context, e *undoEngine, a fsArguments) (string, []localAction, error) {
	return recentReport(ctx, e, a, &SearchCoverage{})
}
func recentReport(ctx context.Context, e *undoEngine, a fsArguments, coverage *SearchCoverage) (string, []localAction, error) {
	files, err := scanRecent(ctx, e, a, time.Now(), os.Open, coverage)
	if err != nil {
		return "", nil, err
	}
	text, actions := formatRecentReport(e.view().Policy, a, files, coverage)
	return text, actions, nil
}

func formatRecentReport(p policyOptions, a fsArguments, files []recentFile, coverage *SearchCoverage) (string, []localAction) {
	if len(files) == 0 {
		if !coverage.Complete {
			next := localAction{kind: "refine_search", label: T("recent.again")}
			if a.searchBudget < 16*maxSearchEntries {
				a.searchBudget = 2 * max(maxSearchEntries, a.searchBudget)
				next = localAction{kind: "continue_search", label: T("recent.continue"), search: &a}
			}
			return coverage.notice(), []localAction{next}
		}
		return T("recent.empty"), nil
	}
	if coverage.Complete && len(files) == 1 && !a.Largest && !files[0].moved {
		path := files[0].path
		return T("recent.found") + " " + displayLiteral(displayLogicalPath(p, path)), fileActions(path)
	}
	var lines []string
	if !coverage.Complete {
		lines = append(lines, coverage.notice())
	}
	if len(files) > 1 && !a.Largest {
		lines = append(lines, T("recent.refine"))
	}
	if a.Largest && coverage.Complete {
		lines = append(lines, T("guard.downloads"))
	}
	var actions []localAction
	for i, f := range files {
		path := displayLogicalPath(p, f.path)
		line := f.modified.Format("2006-01-02 15:04") + "  " + displayLiteral(path)
		if a.Largest {
			line = fmt.Sprintf("%.1f MiB  %s", float64(f.size)/(1<<20), displayLiteral(path))
		}
		if f.moved {
			line += " · " + T("recent.moved")
		}
		lines = append(lines, line)
		if i < 5 {
			actions = append(actions, fileActions(f.path)...)
		}
	}
	return strings.Join(lines, "\n"), actions
}
