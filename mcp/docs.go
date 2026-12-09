package mcp

import (
	"fmt"
	"sort"
	"strings"
)

const (
	maxSections   = 3
	maxSectionLen = 8000
)

type section struct {
	title  string
	parent string
	body   string
}

// sections splits the reference at its ## and ### headings, ignoring any inside
// a fenced code block, where # starts a comment.
func sections(doc string) []section {
	var out []section
	var cur *section
	var parent string
	inFence := false

	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
		}

		level := 0
		if !inFence {
			if strings.HasPrefix(line, "### ") {
				level = 3
			} else if strings.HasPrefix(line, "## ") {
				level = 2
			}
		}

		if level == 0 {
			if cur != nil {
				cur.body += line + "\n"
			}
			continue
		}

		title := strings.TrimSpace(strings.TrimLeft(line, "#"))
		if level == 2 {
			parent = title
			out = append(out, section{title: title})
		} else {
			out = append(out, section{title: title, parent: parent})
		}
		cur = &out[len(out)-1]
	}
	return out
}

func (s section) heading() string {
	if s.parent == "" {
		return s.title
	}
	return s.parent + " › " + s.title
}

func sectionList(doc string) string {
	var b strings.Builder
	b.WriteString("Sections of the Dex language reference (search with a query to read one):\n\n")
	for _, s := range sections(doc) {
		if s.parent != "" {
			b.WriteString("  ")
		}
		b.WriteString(s.title + "\n")
	}
	return b.String()
}

// search ranks a section holding every word of the query ahead of one that does
// not, then by heading matches, then by mentions in the body. Body mentions are
// capped, or a long section that names "struct" everywhere outranks the one
// titled for it.
func search(doc, query string) string {
	terms := strings.Fields(strings.ToLower(query))
	type scored struct {
		section
		score int
	}

	var hits []scored
	for _, s := range sections(doc) {
		title := strings.ToLower(s.heading())
		body := strings.ToLower(s.body)
		score, matched := 0, 0
		for _, t := range terms {
			n := min(strings.Count(body, t), 5)
			if strings.Contains(title, t) {
				n += 50
			}
			if n > 0 {
				matched++
			}
			score += n
		}

		if matched == 0 {
			continue
		}

		if matched == len(terms) {
			score += 1000
		}
		hits = append(hits, scored{s, score})
	}

	if len(hits) == 0 {
		return fmt.Sprintf("nothing in the reference mentions %q; call docs with no query to see its sections", query)
	}

	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	var b strings.Builder
	for i, h := range hits {
		if i == maxSections {
			break
		}
		body := strings.TrimSpace(h.body)
		if len(body) > maxSectionLen {
			body = body[:maxSectionLen] + "\n… (section continues; search for something narrower)"
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", h.heading(), body)
	}

	if len(hits) > maxSections {
		var more []string
		for _, h := range hits[maxSections:min(len(hits), maxSections+8)] {
			more = append(more, h.heading())
		}
		fmt.Fprintf(&b, "Also mentioned in: %s\n", strings.Join(more, "; "))
	}
	return b.String()
}
