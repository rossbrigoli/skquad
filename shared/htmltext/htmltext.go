// Package htmltext extracts readable text from HTML documents for agent
// consumption (TG-3, docs/tool-gateway.md §6.1 "html → readable
// text"). It is a deliberately small, dependency-free state machine:
//
//   - drops <script>, <style>, <head>, template blocks and comments
//   - preserves <title> text (it is readable content)
//   - inserts newlines at block-level tag boundaries
//   - decodes the common named entities and numeric &#...; references
//   - collapses runs of whitespace and blank lines
//
// It is NOT a full HTML parser; malformed markup degrades gracefully to
// "tags stripped, text kept".
package htmltext

import (
	"html"
	"strings"
	"unicode"
)

// skipTags are dropped entirely (tag and content).
var skipTags = map[string]bool{
	"script": true, "style": true, "noscript": true,
	"template": true, "svg": true, "iframe": true,
}

// blockTags get a newline boundary so paragraphs/sections don't glue
// together into one unreadable line.
var blockTags = map[string]bool{
	"p": true, "div": true, "br": true, "hr": true, "li": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"section": true, "article": true, "header": true, "footer": true,
	"blockquote": true, "pre": true, "table": true, "tr": true,
	"ul": true, "ol": true, "nav": true, "main": true, "figure": true,
	"figcaption": true, "dd": true, "dt": true,
}

// Extract returns readable text for an HTML document. Empty input
// yields empty output.
func Extract(doc string) string {
	if strings.TrimSpace(doc) == "" {
		return ""
	}
	x := extractor{doc: doc, lower: strings.ToLower(doc)}
	x.b.Grow(len(doc) / 2)

	for i := 0; i < len(doc); {
		if doc[i] == '<' {
			i = x.markup(i)
			continue
		}
		if x.keepsText() {
			x.b.WriteByte(doc[i])
		}
		i++
	}

	return normalize(x.b.String())
}

// extractor is Extract's scanning state.
type extractor struct {
	doc, lower string
	b          strings.Builder
	inSkip     string // tag name of the open skip block
	inHead     bool   // <head> — keep only <title>
	inTitle    bool
}

// keepsText reports whether text outside tags is readable content here.
func (x *extractor) keepsText() bool {
	return x.inSkip == "" && (!x.inHead || x.inTitle)
}

// markup consumes the comment or tag that starts at doc[i] (a '<') and
// returns the index just past it.
func (x *extractor) markup(i int) int {
	if strings.HasPrefix(x.lower[i:], "<!--") {
		if end := strings.Index(x.lower[i+4:], "-->"); end >= 0 {
			return i + 4 + end + 3
		}
		return len(x.doc) // unterminated comment: drop the rest
	}
	end := strings.IndexByte(x.doc[i:], '>')
	if end < 0 {
		// Dangling '<': emit it and stop tag processing.
		x.b.WriteByte('<')
		return i + 1
	}
	tagRaw := x.doc[i+1 : i+end]
	x.tag(tagName(tagRaw), strings.HasPrefix(tagRaw, "/"))
	return i + end + 1
}

// tag applies one opening or closing tag to the state.
func (x *extractor) tag(name string, closing bool) {
	switch {
	case x.inSkip != "":
		if closing && name == x.inSkip {
			x.inSkip = ""
		}
	case skipTags[name]:
		if !closing {
			x.inSkip = name
		}
	case name == "head":
		x.inHead = !closing
	case name == "title":
		x.title(closing)
	case blockTags[name]:
		x.b.WriteString("\n")
	}
}

// title tracks <title>: its text is kept even inside <head>, on a line of
// its own. A stray </title> outside <head> is ignored.
func (x *extractor) title(closing bool) {
	if !x.inHead && closing {
		return
	}
	x.inTitle = !closing
	if !closing {
		x.b.WriteString("\n")
	}
}

// tagName extracts the lowercase tag name from raw tag content
// (handles "/div", "div class=...", "br/").
func tagName(raw string) string {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "/")
	j := 0
	for j < len(s) {
		c := s[j]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '/' || c == '.' {
			break
		}
		j++
	}
	return strings.ToLower(s[:j])
}

// normalize decodes entities and collapses whitespace.
func normalize(s string) string {
	s = html.UnescapeString(s)
	nb := strings.NewReplacer("\u00a0", " ", "\u200b", "", "\ufeff", "")
	s = nb.Replace(s)

	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	prevBlank := true
	for _, ln := range lines {
		ln = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return ' '
			}
			return r
		}, ln)
		ln = strings.TrimSpace(ln)
		if ln == "" {
			if !prevBlank && len(out) > 0 {
				out = append(out, "")
				prevBlank = true
			}
			continue
		}
		ln = strings.Join(strings.Fields(ln), " ")
		out = append(out, ln)
		prevBlank = false
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}
