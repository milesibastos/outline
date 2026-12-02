package mcp

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// This file ports server/mcp/tools/attachments.ts.

func attachmentTools(c *call) []*Tool {
	if !c.can("attachments.create") {
		return nil
	}
	return []*Tool{{
		Name:        "create_attachment",
		Title:       "Create attachment upload",
		Description: "Requests a pre-signed upload URL. Use the returned uploadUrl and form fields to upload a file directly via a multipart POST request (e.g. with curl). The returned attachment URL is returned for use in documents.",
		Input: Schema{
			{Name: "contentType", Kind: String, Description: "The MIME type of the file, e.g. image/png, image/jpeg."},
			{Name: "name", Kind: String, Description: "The filename including extension, e.g. screenshot.png."},
			{Name: "size", Kind: Integer, Coerce: true, Min: Int(0), Description: "The file size in bytes."},
		},
		Run: c.createAttachment,
	}}
}

// upload is the data of attachments.create.
type upload struct {
	UploadURL  string            `json:"uploadUrl"`
	Form       map[string]string `json:"form"`
	Attachment map[string]any    `json:"attachment"`
}

// createAttachment creates a document attachment through
// attachments.create. The Go server's storage takes multipart POST uploads
// only, so the result is always the "post" mode of the Node tool.
func (c *call) createAttachment(args Args) (*Result, error) {
	var u upload
	err := c.api("attachments.create", map[string]any{
		"name":        args.String("name"),
		"contentType": args.String("contentType"),
		"size":        args.Int("size", 0),
		"preset":      files.PresetDocumentAttachment,
	}, &u)
	if err != nil {
		return nil, err
	}
	maxUploadSize, _ := strconv.ParseInt(u.Form["maxUploadSize"], 10, 64)
	uploadURL := c.absolute(u.UploadURL)

	keys := make([]string, 0, len(u.Form))
	for k := range u.Form {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	formArgs := make([]string, len(keys))
	for i, k := range keys {
		formArgs[i] = "--form-string " + quoteShellArgument(k+"="+u.Form[k])
	}
	return Success(map[string]any{
		"mode":          "post",
		"uploadUrl":     uploadURL,
		"form":          u.Form,
		"maxUploadSize": maxUploadSize,
		"curlCommand":   fmt.Sprintf("curl -X POST %s -F 'file=@/path/to/file' '%s'", strings.Join(formArgs, " "), uploadURL),
		"attachment":    c.pathToURL(u.Attachment),
	}), nil
}

// quoteShellArgument quotes a value for a POSIX shell.
func quoteShellArgument(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
