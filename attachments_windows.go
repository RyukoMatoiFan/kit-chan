package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxPendingFiles = 5

type attachment struct {
	name, path, text string
	textFormat
	diskSize                        int64
	SheetCount, TotalRows, ReadRows int
	SheetNames                      []string
	Truncated                       bool
	jpeg                            []byte
	fromScreen, annotated           bool
}

func middleEllipsisFilename(name string, maxRunes int) string {
	r := []rune(name)
	if maxRunes <= 0 {
		return ""
	}
	if len(r) <= maxRunes {
		return name
	}
	tail := min(maxRunes-1, max((maxRunes-1)/2, len([]rune(filepath.Ext(name)))))
	return string(r[:maxRunes-1-tail]) + "…" + string(r[len(r)-tail:])
}

func (c *chatWindow) imageAttachment() *attachment {
	for _, a := range c.pendingAttachments {
		if len(a.jpeg) > 0 {
			return a
		}
	}
	return nil
}
func (c *chatWindow) pendingJPEG() []byte {
	if a := c.imageAttachment(); a != nil {
		return a.jpeg
	}
	return nil
}
func (c *chatWindow) files() []*attachment {
	var out []*attachment
	for _, a := range c.pendingAttachments {
		if len(a.jpeg) == 0 {
			out = append(out, a)
		}
	}
	return out
}
func (c *chatWindow) removePending(image bool) {
	c.pendingAttachments = slices.DeleteFunc(c.pendingAttachments, func(a *attachment) bool { return (len(a.jpeg) > 0) == image })
}
func (a *attachment) caption() string {
	if a.fromScreen {
		if a.annotated {
			return T("chat.screen_annotated_caption")
		}
		return T("chat.screen_caption")
	}
	if a.name == "" {
		return T("chat.image_name")
	}
	label := middleEllipsisFilename(a.name, 30)
	if a.SheetCount > 0 {
		key := "chat.sheets"
		if a.SheetCount%10 == 1 && a.SheetCount%100 != 11 && (a.SheetCount == 1 || i18n.Language() == "ru") {
			key = "chat.sheet"
		} else if a.SheetCount%10 >= 2 && a.SheetCount%10 <= 4 && (a.SheetCount%100 < 12 || a.SheetCount%100 > 14) {
			key = "chat.sheets_few"
		}
		return label + " · " + T(key, a.SheetCount)
	}
	return label + " (" + humanSize(a.diskSize) + ")"
}
func (c *chatWindow) updateAttachmentLabels() {
	if c.hwnd != 0 {
		c.layoutTray(c.rectComposer.Left, c.rectComposer.w(), c.rectComposer.Top)
	}
}

func (c *chatWindow) onDropFolder(dirPath string) {
	c.offerDroppedFolders([]string{dirPath})
}

func (c *chatWindow) offerDroppedFolders(paths []string) {
	for i, path := range paths {
		c.offerFolder(path, nil)
		if pending := c.pendingFolderContinuation; pending != nil && pending.request == nil {
			pending.remaining = paths[i+1:]
			return
		}
	}
}
func (c *chatWindow) attachPaths(paths []string) {
	overflow := false
	var folders []string
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			folders = append(folders, p)
			continue
		}
		if !isSupportedImageExt(filepath.Ext(p)) && len(c.files()) >= maxPendingFiles {
			overflow = true
			continue
		}
		_ = c.attachPath(p)
	}
	c.offerDroppedFolders(folders)
	if overflow {
		c.appendMeta(T("chat.file_limit"))
	}
}

func (c *chatWindow) attachPath(p string) (err error) {
	name := filepath.Base(p)
	defer func() {
		if errors.Is(err, errPrivacyBlocked) {
			c.appendMeta(T(privacyReasonKey(err)))
		} else if err != nil {
			if strings.Contains(err.Error(), name) {
				c.appendMeta(err.Error())
				return
			}
			c.appendMeta(name + " · " + err.Error())
		}
	}()
	if isSupportedImageExt(filepath.Ext(p)) {
		if c.imageAttachment() != nil {
			return inputError(T("err.one_image"))
		}
		pin, e := pinAttachment(p)
		if e != nil {
			return e
		}
		defer pin.close()
		data, e := loadImageFileAsJPEG(p)
		if e != nil {
			if strings.EqualFold(filepath.Ext(p), ".webp") {
				return inputError(T("err.webp"))
			}
			return inputError(T("err.unreadable"))
		}
		st, e := os.Stat(p)
		if e != nil {
			return inputError(T("err.unreadable"))
		}
		return c.addImage(&attachment{name: name, path: p, jpeg: data, diskSize: st.Size()})
	}
	if len(c.files()) >= maxPendingFiles {
		return inputError(T("chat.file_limit"))
	}
	if isTablePath(p) {
		defer c.showFileProgress("status.table")()
	}
	a, err := loadAttachment(p)
	if err != nil {
		return err
	}
	c.attachmentGen++
	c.pendingAttachments = append(c.pendingAttachments, a)
	if a.lowConfidence {
		c.appendMeta(T("chat.legacy"))
	}
	c.updateAttachmentLabels()
	c.fitWindow()
	c.refreshSend()
	return nil
}

func loadAttachment(p string) (*attachment, error) {
	pin, err := pinAttachment(p)
	if err != nil {
		return nil, err
	}
	defer pin.close()
	name := filepath.Base(p)
	ext := strings.ToLower(filepath.Ext(name))
	limit := maxAttachBytes
	switch ext {
	case ".txt", ".md", ".csv":
	case ".pdf", ".docx", ".xlsx":
		limit = maxDocument
	default:
		return nil, inputError(T("err.file_type", name))
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return nil, inputError(T("err.unreadable"))
	}
	if st.Size() > int64(limit) {
		return nil, inputError(T("err.file_large", name, humanSize(st.Size()), humanSize(int64(limit))))
	}
	b, err := limitedFile(p, limit)
	if err != nil {
		return nil, inputError(T("err.unreadable"))
	}
	a := &attachment{name: name, path: p, diskSize: int64(len(b))}
	switch ext {
	case ".pdf":
		a.text, err = pdfText(b)
	case ".docx":
		a.text, err = docxText(b)
	case ".xlsx":
		x, e := parseXLSX(b)
		if e != nil {
			return nil, e
		}
		a.text = x.Text
		a.SheetNames = x.SheetNames
		a.SheetCount = len(x.SheetNames)
		a.TotalRows, a.ReadRows, a.Truncated = x.TotalRows, x.ReadRows, x.Truncated
	default:
		a.text, a.textFormat, err = decodeText(b)
	}
	if err != nil {
		return nil, inputError(T("err.unreadable"))
	}
	if len(a.text) > maxAttachBytes {
		return nil, inputError(T("err.file_large", name, humanSize(int64(len(a.text))), humanSize(maxAttachBytes)))
	}
	if strings.TrimSpace(a.text) == "" {
		return nil, inputError(T("err.file_empty", name))
	}
	return a, nil
}

func (c *chatWindow) composeAttachments(instr string, scope *mutationScope) (string, string, []entryAttachment) {
	var body strings.Builder
	shown := instr
	var atts []entryAttachment
	for _, a := range c.pendingAttachments {
		if a.path != "" {
			scope.selected = append(scope.selected, a.path)
		}
		att := entryAttachment{kind: "file", label: middleEllipsisFilename(a.name, 36), ext: docBadgeExt(a.name), path: a.path}
		if len(a.jpeg) > 0 {
			att.kind = "image"
			att.label = a.caption()
			att.ext = "IMG"
			att.screenRaw = a.jpeg
			att.thumb = c.screenPreview
			if a.fromScreen {
				att.kind = "screen"
				shown += "  " + T("chat.tag_screen")
			} else {
				name := a.name
				if name == "" {
					name = T("chat.image_name")
				}
				shown += "  " + T("chat.tag_image", name)
			}
		} else {
			shown += "  " + T("chat.tag_file", a.name)
			fmt.Fprintf(&body, "<<FILE name=%q>>\n", a.name)
			if a.SheetCount > 0 {
				x := xlsxParsed{SheetNames: a.SheetNames, TotalRows: a.TotalRows, ReadRows: a.ReadRows, Truncated: a.Truncated}
				fmt.Fprintln(&body, x.summary())
				if a.SheetCount > 1 {
					body.WriteString("If the requested sheet is ambiguous, ask with [[CHOICE:sheet name]] for each option.\n")
				}
			}
			body.WriteString(a.text)
			body.WriteString("\n<<END FILE>>\n\n")
		}
		atts = append(atts, att)
	}
	if body.Len() > 0 {
		body.WriteString("Request: ")
	}
	body.WriteString(instr)
	return body.String(), shown, atts
}
