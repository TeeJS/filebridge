package drive

import (
	"path"
	"strings"
)

// ExportTooLarge is the Error code for a document that Google refuses to export.
const ExportTooLarge = "export_too_large"

// exportFormats says what each kind of Google document is saved as. A spreadsheet
// becomes Excel because CSV would hold only its first sheet.
var exportFormats = map[string]struct{ mime, extension string }{
	"application/vnd.google-apps.document":     {"application/pdf", ".pdf"},
	"application/vnd.google-apps.presentation": {"application/pdf", ".pdf"},
	"application/vnd.google-apps.drawing":      {"application/pdf", ".pdf"},
	"application/vnd.google-apps.spreadsheet":  {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"},
}

func exportable(entry File) bool {
	_, found := exportFormats[entry.MIME]
	return found
}

// exported turns a Google document into the file it is saved as. Google makes that file
// when it is asked for, so its size and checksum are not known. The size Drive reports is
// the document's own and would never match.
func exported(entry File) File {
	format := exportFormats[entry.MIME]
	if !strings.EqualFold(path.Ext(entry.Name), format.extension) {
		entry.Name += format.extension
	}
	entry.MIME, entry.Export = format.mime, format.mime
	entry.Size, entry.MD5, entry.SHA256, entry.QuickXor = "", "", "", ""
	return entry
}
