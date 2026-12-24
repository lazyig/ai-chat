package blob

import (
	"path"
	"slices"
	"strings"
)

// Attachment kinds (docs/multimodal-design.md 14): how a type is checked
// at upload and delivered to the models.
const (
	// KindImage: raster images (sent as image blocks, served inline).
	KindImage = "image"
	// KindPDF: PDF documents.
	KindPDF = "pdf"
	// Audio and video: native model media inputs (served as downloads).
	KindAudio = "audio"
	KindVideo = "video"
	// KindText: UTF-8 text (data, markup, source code), stored normalized
	// (no BOM, UTF-16 converted) and sent to every model as a text
	// document; with code execution also into the container.
	KindText = "text"
	// KindFile: binary office/data files (xlsx, xls, docx, pptx). Models
	// cannot read them directly: they are usable only with code execution
	// (uploaded into the container) and are placeholders otherwise.
	KindFile = "file"
)

// Office/data file types (KindFile).
const (
	MIMEXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	MIMEDOCX = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	MIMEPPTX = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	MIMEXLS  = "application/vnd.ms-excel"
)

// Text types (KindText). Each MIME lists its extensions, the first one
// canonical. The client resolves a file's type by extension (browsers
// report many of these inconsistently, e.g. .csv as application/vnd.ms-excel
// on Windows) and declares it; the server checks that the content is text.
const (
	MIMEText     = "text/plain"
	MIMECSV      = "text/csv"
	MIMETSV      = "text/tab-separated-values"
	MIMEMarkdown = "text/markdown"
	MIMEJSON     = "application/json"
	MIMENDJSON   = "application/x-ndjson"
	MIMEXML      = "application/xml"
	MIMEYAML     = "application/yaml"
	MIMEHTML     = "text/html"
)

type fileType struct {
	mime string
	kind string
	exts []string // lower case, without the dot; the first is canonical
}

var fileTypes = []fileType{
	{MIMEPNG, KindImage, []string{"png"}},
	{MIMEJPEG, KindImage, []string{"jpg", "jpeg"}},
	{MIMEWebP, KindImage, []string{"webp"}},
	{MIMEGIF, KindImage, []string{"gif"}},
	{MIMEPDF, KindPDF, []string{"pdf"}},
	{MIMEWAV, KindAudio, []string{"wav"}},
	{MIMEMP3, KindAudio, []string{"mp3"}},
	{MIMEM4A, KindAudio, []string{"m4a"}},
	{MIMEAudioWebM, KindAudio, []string{"webm"}},
	{MIMEOGG, KindAudio, []string{"ogg"}},
	{MIMEMP4, KindVideo, []string{"mp4"}},

	{MIMEText, KindText, []string{"txt", "text", "log", "ini", "cfg", "conf", "env", "properties", "gitignore", "dockerfile", "makefile"}},
	{MIMECSV, KindText, []string{"csv"}},
	{MIMETSV, KindText, []string{"tsv", "tab"}},
	{MIMEMarkdown, KindText, []string{"md", "markdown", "mdx"}},
	{MIMEJSON, KindText, []string{"json", "ipynb", "geojson"}},
	{MIMENDJSON, KindText, []string{"jsonl", "ndjson"}},
	{MIMEXML, KindText, []string{"xml"}},
	{MIMEYAML, KindText, []string{"yaml", "yml"}},
	{MIMEHTML, KindText, []string{"html", "htm"}},
	{"text/css", KindText, []string{"css", "scss", "sass", "less"}},
	{"text/javascript", KindText, []string{"js", "mjs", "cjs", "jsx"}},
	{"text/x-typescript", KindText, []string{"ts", "tsx", "mts", "cts"}},
	{"text/x-python", KindText, []string{"py", "pyi"}},
	{"text/x-go", KindText, []string{"go", "mod"}},
	{"text/x-java", KindText, []string{"java"}},
	{"text/x-kotlin", KindText, []string{"kt", "kts"}},
	{"text/x-c", KindText, []string{"c", "h"}},
	{"text/x-c++", KindText, []string{"cpp", "cc", "cxx", "hpp", "hh", "hxx"}},
	{"text/x-csharp", KindText, []string{"cs"}},
	{"text/x-rust", KindText, []string{"rs"}},
	{"text/x-ruby", KindText, []string{"rb"}},
	{"text/x-php", KindText, []string{"php"}},
	{"text/x-swift", KindText, []string{"swift"}},
	{"text/x-shellscript", KindText, []string{"sh", "bash", "zsh"}},
	{"text/x-sql", KindText, []string{"sql"}},
	{"text/x-r", KindText, []string{"r"}},
	{"text/x-lua", KindText, []string{"lua"}},
	{"text/x-scala", KindText, []string{"scala"}},
	{"text/x-vue", KindText, []string{"vue", "svelte"}},
	{"application/toml", KindText, []string{"toml"}},

	{MIMEXLSX, KindFile, []string{"xlsx"}},
	{MIMEXLS, KindFile, []string{"xls"}},
	{MIMEDOCX, KindFile, []string{"docx"}},
	{MIMEPPTX, KindFile, []string{"pptx"}},
}

func lookup(mime string) (fileType, bool) {
	for _, t := range fileTypes {
		if t.mime == mime {
			return t, true
		}
	}
	return fileType{}, false
}

// MIMETypes lists the accepted upload types.
var MIMETypes = func() []string {
	out := make([]string, 0, len(fileTypes))
	for _, t := range fileTypes {
		out = append(out, t.mime)
	}
	return out
}()

// KindOf returns the kind of an accepted type ("" if not accepted).
func KindOf(mime string) string {
	t, _ := lookup(mime)
	return t.kind
}

// Accepted reports whether mime is an accepted upload type.
func Accepted(mime string) bool { return KindOf(mime) != "" }

// IsText reports whether mime is an accepted text type.
func IsText(mime string) bool { return KindOf(mime) == KindText }

// IsFile reports whether mime is an accepted binary office/data type
// (usable only with code execution).
func IsFile(mime string) bool { return KindOf(mime) == KindFile }

// Extension is the usual file extension (with the dot) for an accepted
// type, "" otherwise.
func Extension(mime string) string {
	if t, ok := lookup(mime); ok {
		return "." + t.exts[0]
	}
	return ""
}

// HasExtension reports whether name ends in one of the extensions of the
// accepted type mime (case-insensitive). A text file named like
// "Dockerfile" (no dot) counts by its whole name; any other name without a
// dot has no extension (a PNG named "png" gets ".png").
func HasExtension(name, mime string) bool {
	t, ok := lookup(mime)
	if !ok {
		return false
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	if ext == "" && t.kind == KindText {
		// Dockerfile, Makefile: text files known by their whole name.
		ext = strings.ToLower(path.Base(name))
	}
	return ext != "" && slices.Contains(t.exts, ext)
}
