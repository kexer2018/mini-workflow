package service

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"unicode/utf8"
)

type llmImage struct {
	MimeType string
	Data     []byte
}

const (
	decomposeMaxImages      = 4
	decomposeMaxImageBytes  = 2 << 20
	decomposeMaxVisionBytes = 4 << 20
)

type decomposeAttachmentContext struct {
	Text        string
	Images      []llmImage
	Count       int
	TextCount   int
	VisionCount int
	Bytes       int
	ImageBytes  int
}

func extractDocxText(data []byte) string {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return ""
		}
		raw, _ := io.ReadAll(io.LimitReader(rc, 8<<20))
		rc.Close()
		return strings.TrimSpace(stripXMLTags(string(raw)))
	}
	return ""
}

// loadDecomposeAttachments loads parsed attachment text and, when the
// assistant supports vision, bounded image payloads for the decompose prompt.
func (s *Service) loadDecomposeAttachments(reqID string, supportsVision bool) decomposeAttachmentContext {
	var out decomposeAttachmentContext
	rows, err := s.DB.Query(`SELECT filename,kind,mime_type,parse_status,content FROM attachments
		WHERE requirement_id=? AND (kind IN ('md','txt','docx','png','jpg','jpeg','webp') OR mime_type LIKE 'image/%')
		ORDER BY rowid`, reqID)
	if err != nil {
		return out
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var filename, kind, mime, status string
		var content []byte
		if rows.Scan(&filename, &kind, &mime, &status, &content) != nil {
			continue
		}
		out.Count++
		if strings.HasPrefix(kind, "image") || kind == "png" || strings.HasPrefix(mime, "image/") {
			if supportsVision && len(out.Images) < decomposeMaxImages && len(content) > 0 &&
				len(content) <= decomposeMaxImageBytes && out.ImageBytes+len(content) <= decomposeMaxVisionBytes {
				if mime == "" {
					mime = "image/png"
				}
				out.Images = append(out.Images, llmImage{MimeType: mime, Data: content})
				out.VisionCount++
				out.ImageBytes += len(content)
				out.Bytes += len(content)
			}
			continue
		}
		if status == "failed" || len(content) == 0 {
			continue
		}
		text := ""
		switch {
		case kind == "md" || kind == "txt" || strings.HasSuffix(strings.ToLower(filename), ".md") || strings.HasSuffix(strings.ToLower(filename), ".txt"):
			if utf8.Valid(content) {
				text = string(content)
			}
		case kind == "docx" || strings.HasSuffix(strings.ToLower(filename), ".docx"):
			text = extractDocxText(content)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		text = truncateRunes(text, 6000)
		parts = append(parts, "### 附件: "+filename+"\n"+text)
		out.TextCount++
		out.Bytes += len(text)
	}
	if len(parts) > 0 {
		// Total attachment budget is roughly 3000 tokens (~6000 CJK runes).
		out.Text = truncateToPromptBudget(strings.Join(parts, "\n\n"), 3000)
	}
	return out
}
