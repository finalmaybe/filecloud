// Package xmltext reads UTF-8 and BOM-marked UTF-16 XML documents.
package xmltext

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	"golang.org/x/text/encoding/unicode"
)

func NewDecoder(r io.Reader) *xml.Decoder {
	b := bufio.NewReader(r)
	prefix, _ := b.Peek(2)
	order := unicode.BigEndian
	switch {
	case bytes.Equal(prefix, []byte{0xff, 0xfe}):
		order = unicode.LittleEndian
	case bytes.Equal(prefix, []byte{0xfe, 0xff}):
	default:
		if prefix, _ := b.Peek(3); bytes.Equal(prefix, []byte{0xef, 0xbb, 0xbf}) {
			_, _ = b.Discard(3)
		}
		return xml.NewDecoder(b)
	}
	d := xml.NewDecoder(unicode.UTF16(order, unicode.ExpectBOM).NewDecoder().Reader(b))
	d.CharsetReader = func(label string, decoded io.Reader) (io.Reader, error) {
		if strings.EqualFold(label, "utf-16") || (order == unicode.LittleEndian && strings.EqualFold(label, "utf-16le")) || (order == unicode.BigEndian && strings.EqualFold(label, "utf-16be")) {
			return decoded, nil
		}
		return nil, fmt.Errorf("XML encoding %q conflicts with UTF-16 BOM", label)
	}
	return d
}
