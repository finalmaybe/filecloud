package officepreview

import (
	"archive/zip"
	"encoding/xml"
	"strings"
)

const (
	wordXMLLimit        = 8 << 20
	wordPart            = "word/document.xml"
	wordNamespace       = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	strictWordNamespace = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	compatNamespace     = "http://schemas.openxmlformats.org/markup-compatibility/2006"
)

func readWord(archive *zip.Reader) Document {
	var part *zip.File
	for _, entry := range archive.File {
		if entry.Name == wordPart {
			if part != nil {
				return Document{Notice: unsupportedNotice}
			}
			part = entry
		}
	}
	if part == nil || part.Flags&1 != 0 {
		return Document{Notice: unsupportedNotice}
	}
	if part.UncompressedSize64 > wordXMLLimit {
		return Document{Notice: unzipLimitNotice}
	}
	r, err := part.Open()
	if err != nil {
		return Document{Notice: unsupportedNotice}
	}
	defer r.Close()

	var namespace string
	var seenBody, inBody, seenParagraph bool
	var paragraphs, textDepth, excludedDepth int
	var alternatives wordAlternatives
	var text strings.Builder
	budget := textBudget{remaining: textLimit}
	appendText := func(value string) { text.WriteString(budget.take(value)) }
	valid := walkXML(r, func(token xml.Token, depth int) bool {
		if !alternatives.visible(token, depth) {
			return true
		}
		if excludedDepth != 0 {
			if _, end := token.(xml.EndElement); end && depth == excludedDepth {
				excludedDepth = 0
			}
			return true
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 1 {
				namespace = token.Name.Space
				return token.Name.Local == "document" && (namespace == wordNamespace || namespace == strictWordNamespace)
			}
			if token.Name.Space != namespace {
				return true
			}
			if depth == 2 && token.Name.Local == "body" {
				if seenBody {
					return false
				}
				seenBody, inBody = true, true
			}
			if !inBody {
				return true
			}
			if token.Name.Local == "moveFrom" || token.Name.Local == "del" {
				excludedDepth = depth
				return true
			}
			if token.Name.Local == "p" {
				if seenParagraph {
					appendText("\n")
				}
				seenParagraph = true
				paragraphs++
			}
			if paragraphs > 0 {
				switch token.Name.Local {
				case "t":
					textDepth = depth
				case "br", "cr":
					appendText("\n")
				case "tab":
					appendText("\t")
				}
			}
		case xml.EndElement:
			if depth == textDepth {
				textDepth = 0
			}
			if token.Name.Space == namespace && inBody {
				if token.Name.Local == "p" && paragraphs > 0 {
					paragraphs--
				}
				if depth == 2 {
					inBody = false
				}
			}
		case xml.CharData:
			if depth == textDepth && textDepth > 0 && !budget.truncated {
				appendText(string(token))
			}
		}
		return true
	})
	if !valid || !seenBody {
		return Document{Notice: unsupportedNotice}
	}
	if budget.truncated {
		return Document{Text: text.String(), Notice: "预览内容已截断，最多显示 256 KiB。可下载原文件查看全文。"}
	}
	if strings.TrimSpace(text.String()) == "" {
		return Document{Notice: "此文档没有可预览的正文文字。"}
	}
	return Document{Text: text.String()}
}

// AlternateContent selects the first Choice whose required namespaces we read,
// or Fallback. Prefixes in Requires use the bindings in scope at that Choice.
type wordAlternatives struct {
	prefixes []wordPrefix
	taken    []bool
	skip     int
}

type wordPrefix struct {
	name, namespace string
	depth           int
}

func (a *wordAlternatives) visible(token xml.Token, depth int) bool {
	if a.skip != 0 && depth > a.skip {
		return false
	}
	switch t := token.(type) {
	case xml.StartElement:
		for _, attr := range t.Attr {
			if attr.Name.Space == "xmlns" {
				a.prefixes = append(a.prefixes, wordPrefix{attr.Name.Local, attr.Value, depth})
			}
		}
		if t.Name.Space != compatNamespace {
			break
		}
		switch t.Name.Local {
		case "AlternateContent":
			a.taken = append(a.taken, false)
		case "Choice", "Fallback":
			if len(a.taken) == 0 {
				break
			}
			i := len(a.taken) - 1
			if a.taken[i] || (t.Name.Local == "Choice" && !a.supportsChoice(t)) {
				a.skip = depth
			} else {
				a.taken[i] = true
			}
		}
	case xml.EndElement:
		for i := len(a.prefixes) - 1; i >= 0 && a.prefixes[i].depth == depth; i-- {
			a.prefixes = a.prefixes[:i]
		}
		if depth == a.skip {
			a.skip = 0
			return false
		}
		if t.Name == (xml.Name{Space: compatNamespace, Local: "AlternateContent"}) && len(a.taken) > 0 {
			a.taken = a.taken[:len(a.taken)-1]
		}
	}
	return a.skip == 0
}

func (a *wordAlternatives) supportsChoice(t xml.StartElement) bool {
	for _, attr := range t.Attr {
		if attr.Name != (xml.Name{Local: "Requires"}) {
			continue
		}
		names := strings.Fields(attr.Value)
		for _, name := range names {
			supported := false
			for i := len(a.prefixes) - 1; i >= 0; i-- {
				p := a.prefixes[i]
				if p.name == name {
					supported = p.namespace == wordNamespace || p.namespace == strictWordNamespace
					break
				}
			}
			if !supported {
				return false
			}
		}
		return len(names) > 0
	}
	return false
}
