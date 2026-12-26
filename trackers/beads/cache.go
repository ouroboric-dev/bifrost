// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
)

// cacheName is the folder below a database in which Dolt keeps the git repositories that it syncs through. A sync runs
// only when that folder is as git writes it.
const cacheName = "git-remote-cache"

// cacheIndex finds where the cache begins in parts, right after a .dolt folder: Dolt always makes it there, so a
// database named like the cache cannot stand in for it. -1 when there is none.
func cacheIndex(parts []string) int {
	for i, p := range parts {
		if p == cacheName && i > 0 && parts[i-1] == ".dolt" {
			return i
		}
	}
	return -1
}

// maxGitConfig is far above what git writes in such a repository.
const maxGitConfig = 4 << 10

// checkCache looks, before a sync in containers, through all of the scope folder, wherever bd's database lies in it. It returns "", or why no sync may run.
func (r *runner) checkCache() string {
	if !r.s.container {
		return "" // on the host, bd and git are the operator's own
	}
	if why := r.checkFiles(); why != "" {
		return why
	}
	return r.checkBeads()
}

// checkFiles looks for the git caches and for links. Dolt's own storage, below the database and outside the cache,
// makes and removes a file of its own as it runs; one that vanishes during the walk is not missing.
func (r *runner) checkFiles() string {
	var found string // what is not as git writes it
	err := filepath.WalkDir(r.s.dir, func(path string, d fs.DirEntry, err error) error {
		rel := strings.TrimPrefix(path, r.s.dir+string(filepath.Separator))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && cacheIndex(strings.Split(rel, "/")) < 0 {
				return nil
			}
			found = rel
			return fs.SkipAll
		}
		if !r.asGitWrites(path, rel, d) {
			found = rel
			return fs.SkipAll
		}
		return nil
	})
	if err == nil && found == "" {
		return ""
	}
	parts := strings.Split(found, "/")
	i := cacheIndex(parts)
	if len(parts) > 0 && parts[0] == ".beads" && isLink(filepath.Join(r.s.dir, found)) && i < 0 {
		return "a link lies below .beads, so nothing is synced: " + printable(found) + "; a person can remove it"
	}
	if i < 0 {
		return "the scope folder cannot be searched for the git cache of the database: " + printable(found)
	}
	return "the git cache of the database is not as git writes it: " + printable(found) + "; a person can remove the folder " +
		printable(strings.Join(parts[:i+1], "/")) + ", and bd makes it again"
}

// asGitWrites judges one entry of the scope folder, and follows no link. It is an allow list for every config of the
// cache, and refuses the other files through which git would take a setting, an object or a repository from elsewhere.
func (r *runner) asGitWrites(path, rel string, d fs.DirEntry) bool {
	parts := strings.Split(rel, "/")
	i := cacheIndex(parts)
	switch {
	case d.Type()&fs.ModeSymlink != 0 && (parts[0] == ".beads" || i >= 0):
		return false // a folder of the database is where it seems to be
	case i < 0:
		return true
	case i == len(parts)-1:
		return d.IsDir()
	case slices.Contains(parts[i+1:], cacheName):
		return false // a cache holds no second one
	}
	inside := parts[i+1:] // the cache's id, repo.git and what lies in it
	name := d.Name()
	if len(inside) > 2 && inside[1] == "repo.git" && (inside[2] == "refs" || inside[2] == "logs") {
		return true // a branch may have any name
	}
	switch parent := parts[len(parts)-2]; {
	case name == "repo.git":
		return d.IsDir()
	case !d.IsDir() && (parent == "remotes" || parent == "branches"):
		return false
	case name == "config.worktree", name == "commondir", name == "alternates", name == "http-alternates":
		return false
	case name == "config":
		return d.Type().IsRegular() && gitConfigAllowed(path, strings.TrimPrefix(r.s.remote, "git+"))
	}
	return true
}

// gitConfigAllowed reports that every line of the config at path is one that git writes for the remote url.
func gitConfigAllowed(path, url string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // below the scope folder
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxGitConfig+1))
	if err != nil || len(data) > maxGitConfig {
		return false
	}
	allowed := map[string][]string{
		"[core]":            {"\trepositoryformatversion = 0", "\tfilemode = true", "\tfilemode = false", "\tbare = true"},
		`[remote "origin"]`: {"\turl = " + url, "\tfetch = +refs/heads/*:refs/remotes/origin/*"},
	}
	section := ""
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if _, ok := allowed[line]; ok {
			section = line
		} else if !slices.Contains(allowed[section], line) {
			return false
		}
	}
	return true
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

// printable is a name from the folder, fit for a message.
func printable(name string) string {
	name = strings.Map(func(c rune) rune {
		if isControl(c) || unicode.Is(unicode.Cf, c) {
			return '?'
		}
		return c
	}, name)
	if len(name) > 300 {
		name = strings.ToValidUTF8(name[:300], "")
	}
	return name
}
