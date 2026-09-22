package jenkins

import (
	"html"
	"strings"

	xhtml "golang.org/x/net/html"
)

// wfapi logs contain console annotations as HTML. Convert those annotations to
// text here; the UI must continue rendering logs as text, never executable HTML.
// Preserve unknown tags because build output may contain literal XML or generics.
func stageLogText(input string) string {
	z := xhtml.NewTokenizer(strings.NewReader(input))
	var out strings.Builder
	var spans []bool
	hidden := false
	for {
		kind := z.Next()
		raw := string(z.Raw())
		if kind == xhtml.ErrorToken {
			return out.String()
		}
		if kind == xhtml.TextToken {
			if !hidden {
				out.WriteString(html.UnescapeString(raw))
			}
			continue
		}
		token := z.Token()
		if token.Data == "span" {
			switch kind {
			case xhtml.StartTagToken:
				spans = append(spans, hidden)
				for _, attr := range token.Attr {
					if attr.Key == "hidden" {
						hidden = true
					}
					if attr.Key == "style" {
						for _, declaration := range strings.Split(attr.Val, ";") {
							key, value, ok := strings.Cut(declaration, ":")
							if ok && strings.EqualFold(strings.TrimSpace(key), "display") && strings.EqualFold(strings.TrimSpace(strings.SplitN(value, "!", 2)[0]), "none") {
								hidden = true
							}
						}
					}
				}
			case xhtml.EndTagToken:
				if len(spans) > 0 {
					hidden = spans[len(spans)-1]
					spans = spans[:len(spans)-1]
				}
			}
			continue
		}
		if hidden {
			continue
		}
		switch token.Data {
		case "b", "strong", "i", "em", "a":
			// Keep the annotation's visible text, dropping formatting and links.
		case "br":
			if kind != xhtml.EndTagToken {
				out.WriteByte('\n')
			}
		default:
			out.WriteString(raw)
		}
	}
}
