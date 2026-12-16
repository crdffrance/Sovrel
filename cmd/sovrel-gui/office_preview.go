package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"unicode/utf8"
)

// Extract plain text in memory only. Do not follow links, resolve external
// XML references, extract archive paths or invoke an office suite.
func officePreview(data []byte) []byte {
	if len(data) > 1<<20 {
		return nil
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) > 512 {
		return nil
	}
	for _, f := range archive.File {
		if f.Name != "word/document.xml" && f.Name != "content.xml" {
			continue
		}
		if f.UncompressedSize64 > 2<<20 {
			return nil
		}
		r, e := f.Open()
		if e != nil {
			return nil
		}
		defer r.Close()
		decoder := xml.NewDecoder(io.LimitReader(r, 2<<20+1))
		var out strings.Builder
		depth, paragraph := 0, 0
		for {
			token, e := decoder.Token()
			if e == io.EOF && depth == 0 {
				return []byte(out.String())
			}
			if e != nil {
				return nil
			}
			switch v := token.(type) {
			case xml.Directive:
				return nil
			case xml.StartElement:
				depth++
				if depth > 64 {
					return nil
				}
				if v.Name.Local == "p" || v.Name.Local == "h" {
					paragraph = depth
				}
			case xml.EndElement:
				if depth == paragraph {
					out.WriteByte('\n')
					paragraph = 0
				}
				depth--
			case xml.CharData:
				if paragraph != 0 {
					out.Write(v)
				}
			}
			if out.Len() > 16384 {
				b := []byte(out.String())[:16384]
				for !utf8.Valid(b) {
					b = b[:len(b)-1]
				}
				return append(b, []byte("\n…")...)
			}
		}
	}
	return nil
}
