// SPDX-License-Identifier: AGPL-3.0-only

package backlog

import (
	"strconv"
	"strings"
)

const (
	bodyOpen  = "<!-- ygg-body -->"
	bodyClose = "<!-- /ygg-body -->"
	addIDMark = "<!-- ygg-add-id: "
)

var (
	stagePrefixes  = []string{"- **Stage:** ", "Stage: "}
	reportPrefixes = []string{"- **Report:** ", "Report: "}
)

// file is a backlog.md that keeps every byte of its input.
type file struct {
	data  []byte
	lines []string // data split on \n only
	items []*item
}

// item is one "### B-<digits>: <title>" section.
type item struct {
	key      string
	number   uint64
	title    string
	start    int   // line of the heading
	end      int   // line after the last line of the section
	stages   []int // lines of the Stage lines
	words    []string
	report   []int    // lines of the Report lines
	addIDs   []int    // lines of the add-id lines
	comments []string // text of each Report line, in file order
	body     string
}

// parse splits data into lines and finds the items.
func parse(data []byte) *file {
	f := &file{data: data, lines: strings.Split(string(data), "\n")}
	offsets := make([]int, len(f.lines))
	pos := 0
	for i, l := range f.lines {
		offsets[i] = pos
		pos += len(l) + 1
	}
	var cur *item
	for i, l := range f.lines {
		if strings.HasPrefix(l, "### ") || strings.HasPrefix(l, "## ") {
			if cur != nil {
				cur.end = i
				cur = nil
			}
			if key, num, title, ok := heading(l); ok {
				cur = &item{key: key, number: num, title: title, start: i, end: len(f.lines)}
				f.items = append(f.items, cur)
			}
			continue
		}
		if cur == nil {
			continue
		}
		if w, ok := prefixed(l, stagePrefixes); ok {
			cur.stages = append(cur.stages, i)
			cur.words = append(cur.words, stageWord(w))
		} else if text, ok := prefixed(l, reportPrefixes); ok {
			cur.report = append(cur.report, i)
			cur.comments = append(cur.comments, commentText(text))
		} else if strings.HasPrefix(l, addIDMark) {
			cur.addIDs = append(cur.addIDs, i)
		}
	}
	for _, it := range f.items {
		it.body = f.bodyOf(it, offsets)
	}
	return f
}

// heading reads "### B-<digits>: <title>".
func heading(l string) (key string, num uint64, title string, ok bool) {
	rest, found := strings.CutPrefix(l, "### B-")
	if !found {
		return "", 0, "", false
	}
	n := 0
	for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
		n++
	}
	digits, tail := rest[:n], rest[n:]
	title, found = strings.CutPrefix(tail, ": ")
	if n == 0 || !found {
		return "", 0, "", false
	}
	num, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		num = ^uint64(0)
	}
	return "B-" + digits, num, title, true
}

// commentIDMark starts the id that ends a Report line.
const commentIDMark = "<!-- ygg-comment-id: "

// commentText drops the " <!-- ygg-comment-id: ... -->" that ends a Report line.
func commentText(text string) string {
	if i := strings.LastIndex(text, " "+commentIDMark); i >= 0 && strings.HasSuffix(text, " -->") {
		return text[:i]
	}
	return text
}

func prefixed(l string, prefixes []string) (string, bool) {
	for _, p := range prefixes {
		if rest, ok := strings.CutPrefix(l, p); ok {
			return rest, true
		}
	}
	return "", false
}

func stageWord(rest string) string {
	w := strings.Trim(rest, " \t")
	return strings.TrimSuffix(w, ".")
}

func (f *file) bodyOf(it *item, offsets []int) string {
	open := -1
	for i := it.start + 1; i < it.end; i++ {
		switch {
		case open < 0 && f.lines[i] == bodyOpen:
			open = i
		case open >= 0 && f.lines[i] == bodyClose:
			from := offsets[open] + len(f.lines[open]) + 1
			to := offsets[i] - 1
			if to < from {
				return ""
			}
			return string(f.data[from:to])
		}
	}
	skip := map[int]bool{}
	for _, set := range [][]int{it.stages, it.report, it.addIDs} {
		for _, i := range set {
			skip[i] = true
		}
	}
	var kept []string
	for i := it.start + 1; i < it.end; i++ {
		if !skip[i] {
			kept = append(kept, f.lines[i])
		}
	}
	for len(kept) > 0 && blank(kept[0]) {
		kept = kept[1:]
	}
	for len(kept) > 0 && blank(kept[len(kept)-1]) {
		kept = kept[:len(kept)-1]
	}
	return strings.Join(kept, "\n")
}

func blank(l string) bool { return strings.Trim(l, " \t") == "" }
