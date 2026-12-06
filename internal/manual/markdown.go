package manual

import (
	"html"
	"regexp"
	"strings"
)

// A small Markdown renderer for the manual, so it needs no extra
// dependency. It knows what the manual uses and nothing more:
//
//	# / ## / ### headings (with ids for links), paragraphs,
//	- and 1. lists (one level of nesting by indenting two spaces),
//	```lang label   fenced code ("label", e.g. Linux or Windows, is shown above it),
//	> blockquotes (rendered as a note box),
//	| tables |, ![alt](img/x.png) images on their own line (a figure with caption),
//	**bold**, *italic*, `code` and [links](url) inside text.
//
// Everything is HTML-escaped first, so the pages can't inject markup.

// Heading is one h2/h3 of a page, for the "On this page" list.
type Heading struct {
	Level int
	ID    string
	Text  string
}

// render turns Markdown into HTML and returns the page's h1 and its
// h2/h3 headings.
func render(src string) (body, title string, heads []Heading) {
	var b strings.Builder
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	used := map[string]int{}
	for i := 0; i < len(lines); {
		line := lines[i]
		trim := strings.TrimSpace(line)
		switch {
		case trim == "":
			i++
		case strings.HasPrefix(trim, "```"):
			info := strings.Fields(strings.TrimPrefix(trim, "```"))
			lang, label := "", ""
			if len(info) > 0 {
				lang = info[0]
			}
			if len(info) > 1 {
				label = strings.Join(info[1:], " ")
			}
			i++
			var code []string
			for i < len(lines) && strings.TrimSpace(lines[i]) != "```" {
				code = append(code, lines[i])
				i++
			}
			i++ // closing fence
			b.WriteString(`<div class="code">`)
			if label != "" {
				b.WriteString(`<div class="code-label">` + html.EscapeString(label) + `</div>`)
			}
			b.WriteString(`<button type="button" class="copy" aria-label="Copy">Copy</button><pre><code`)
			if lang != "" {
				b.WriteString(` class="lang-` + html.EscapeString(lang) + `"`)
			}
			b.WriteString(">" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre></div>\n")
		case strings.HasPrefix(trim, "#"):
			level := len(trim) - len(strings.TrimLeft(trim, "#"))
			text := strings.TrimSpace(trim[level:])
			if level > 4 {
				level = 4
			}
			id := slug(text, used)
			plain := strings.NewReplacer("`", "", "**", "", "*", "").Replace(text)
			if level == 1 && title == "" {
				title = plain
			}
			if level == 2 || level == 3 {
				heads = append(heads, Heading{level, id, plain})
			}
			tag := "h" + string(rune('0'+level))
			b.WriteString("<" + tag + ` id="` + id + `">` + inline(text))
			if level > 1 {
				b.WriteString(` <a class="anchor" href="#` + id + `" aria-label="Link to this section">#</a>`)
			}
			b.WriteString("</" + tag + ">\n")
			i++
		case strings.HasPrefix(trim, "!["):
			if alt, src, ok := image(trim); ok {
				b.WriteString(`<figure><a href="` + html.EscapeString(src) + `" target="_blank"><img src="` + html.EscapeString(src) +
					`" alt="` + html.EscapeString(alt) + `" loading="lazy"></a><figcaption>` + inline(alt) + "</figcaption></figure>\n")
			} else {
				b.WriteString("<p>" + inline(trim) + "</p>\n")
			}
			i++
		case strings.HasPrefix(trim, ">"):
			var quote []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				quote = append(quote, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")))
				i++
			}
			inner, _, _ := render(strings.Join(quote, "\n"))
			b.WriteString(`<div class="note">` + inner + "</div>\n")
		case strings.HasPrefix(trim, "|"):
			var rows []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
				rows = append(rows, strings.TrimSpace(lines[i]))
				i++
			}
			b.WriteString(table(rows))
		case isListItem(line):
			i = list(lines, i, &b)
		default:
			var para []string
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "```") || strings.HasPrefix(t, ">") ||
					strings.HasPrefix(t, "|") || strings.HasPrefix(t, "![") || isListItem(lines[i]) {
					break
				}
				para = append(para, t)
				i++
			}
			b.WriteString("<p>" + inline(strings.Join(para, " ")) + "</p>\n")
		}
	}
	return b.String(), title, heads
}

var (
	orderedRe = regexp.MustCompile(`^(\s*)(\d+)\.\s+(.*)$`)
	bulletRe  = regexp.MustCompile(`^(\s*)[-*]\s+(.*)$`)
)

func isListItem(line string) bool { return orderedRe.MatchString(line) || bulletRe.MatchString(line) }

// list renders a list starting at lines[i] (and nested lists indented by
// two or more spaces), returning the index after it.
func list(lines []string, i int, b *strings.Builder) int {
	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }
	base := indent(lines[i])
	ordered := orderedRe.MatchString(lines[i])
	tag := "ul"
	if ordered {
		tag = "ol"
	}
	b.WriteString("<" + tag + ">\n")
	open := false
	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			// A blank line ends the list unless the next line continues it.
			if i+1 < len(lines) && isListItem(lines[i+1]) && indent(lines[i+1]) >= base {
				i++
				continue
			}
			break
		}
		ind := indent(line)
		switch {
		case isListItem(line) && ind == base:
			if open {
				b.WriteString("</li>\n")
			}
			text := ""
			if m := orderedRe.FindStringSubmatch(line); m != nil {
				text = m[3]
			} else if m := bulletRe.FindStringSubmatch(line); m != nil {
				text = m[2]
			}
			b.WriteString("<li>" + inline(text))
			open = true
			i++
		case isListItem(line) && ind > base:
			i = list(lines, i, b)
		case ind > base && !isListItem(line):
			// A continuation line of the item (or a code block inside it).
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				var block []string
				block = append(block, strings.TrimSpace(line))
				i++
				for i < len(lines) {
					block = append(block, strings.TrimPrefix(lines[i], strings.Repeat(" ", ind)))
					if strings.TrimSpace(lines[i]) == "```" {
						i++
						break
					}
					i++
				}
				inner, _, _ := render(strings.Join(block, "\n"))
				b.WriteString(inner)
			} else {
				b.WriteString(" " + inline(strings.TrimSpace(line)))
				i++
			}
		default:
			if open {
				b.WriteString("</li>\n")
			}
			b.WriteString("</" + tag + ">\n")
			return i
		}
	}
	if open {
		b.WriteString("</li>\n")
	}
	b.WriteString("</" + tag + ">\n")
	return i
}

func table(rows []string) string {
	cells := func(r string) []string {
		r = strings.Trim(r, "|")
		parts := strings.Split(r, "|")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}
	var b strings.Builder
	b.WriteString(`<div class="table"><table>`)
	for n, r := range rows {
		if n == 1 && strings.Trim(strings.ReplaceAll(strings.ReplaceAll(r, "|", ""), " ", ""), "-:") == "" {
			continue // the --- separator row
		}
		tag := "td"
		if n == 0 {
			tag = "th"
			b.WriteString("<thead>")
		}
		b.WriteString("<tr>")
		for _, c := range cells(r) {
			b.WriteString("<" + tag + ">" + inline(c) + "</" + tag + ">")
		}
		b.WriteString("</tr>")
		if n == 0 {
			b.WriteString("</thead><tbody>")
		}
	}
	b.WriteString("</tbody></table></div>\n")
	return b.String()
}

var imageRe = regexp.MustCompile(`^!\[([^\]]*)\]\(([^)\s]+)\)$`)

func image(s string) (alt, src string, ok bool) {
	m := imageRe.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

var (
	codeRe   = regexp.MustCompile("`([^`]+)`")
	boldRe   = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	italicRe = regexp.MustCompile(`(^|[^*\w])\*([^*\s][^*]*)\*`)
	linkRe   = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
)

// inline renders text-level Markdown. Code spans are cut out first so
// their content is shown literally.
func inline(s string) string {
	var codes []string
	s = codeRe.ReplaceAllStringFunc(s, func(m string) string {
		codes = append(codes, "<code>"+html.EscapeString(m[1:len(m)-1])+"</code>")
		return "\x00" + string(rune('A'+len(codes)-1)) + "\x00"
	})
	s = html.EscapeString(s)
	s = linkRe.ReplaceAllStringFunc(s, func(m string) string {
		p := linkRe.FindStringSubmatch(m)
		href := p[2]
		if strings.HasPrefix(strings.ToLower(html.UnescapeString(href)), "javascript:") {
			href = "#"
		}
		ext := ""
		if strings.HasPrefix(href, "http") {
			ext = ` target="_blank" rel="noopener"`
		}
		return `<a href="` + href + `"` + ext + ">" + p[1] + "</a>"
	})
	s = boldRe.ReplaceAllString(s, "<strong>$1</strong>")
	s = italicRe.ReplaceAllString(s, "$1<em>$2</em>")
	for i, c := range codes {
		s = strings.Replace(s, "\x00"+string(rune('A'+i))+"\x00", c, 1)
	}
	return s
}

// slug makes a heading id: lower case, letters and digits, dashes.
func slug(text string, used map[string]int) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	id := strings.TrimSuffix(b.String(), "-")
	if id == "" {
		id = "section"
	}
	used[id]++
	if n := used[id]; n > 1 {
		id += "-" + string(rune('0'+n))
	}
	return id
}
