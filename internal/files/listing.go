package files

import (
	"html/template"
	"io/fs"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/thirathawat/file-server/internal/http1"
)

var listingPage = template.Must(template.New("listing").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width">
<meta name="color-scheme" content="light dark">
<title>{{.Path}}</title>
</head>
<body>
<h1>{{.Path}}</h1>
<table>
<tr><th align="left">Name</th><th>Bytes</th><th>Modified (UTC)</th></tr>
{{if .HasParent}}<tr><td><a href="../">../</a></td><td></td><td></td></tr>
{{end}}{{range .Entries}}<tr><td><a href="{{.Link}}">{{.Name}}</a></td><td>{{.Size}}</td><td>{{.Modified}}</td></tr>
{{end}}</table>
</body>
</html>
`))

// entry is a line of a listing.
type entry struct {
	Name     string
	Link     string
	Size     string
	Modified string
}

// listingResponse returns a page with links to the files in a directory, which is at path.
func listingResponse(directory *os.File, path string) (*http1.Response, error) {
	children, err := directory.Readdir(-1)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(children, func(a, b fs.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
	var entries []entry
	for _, child := range children {
		entries = append(entries, newEntry(child))
	}
	var page strings.Builder
	err = listingPage.Execute(&page, struct {
		Path      string
		HasParent bool
		Entries   []entry
	}{path, path != "/", entries})
	if err != nil {
		return nil, err
	}
	return &http1.Response{
		Status:  http1.StatusOK,
		Header:  textproto.MIMEHeader{"Content-Type": {"text/html; charset=utf-8"}},
		Content: http1.Text(page.String()),
	}, nil
}

func newEntry(info fs.FileInfo) entry {
	e := entry{Name: info.Name(), Modified: info.ModTime().UTC().Format("2006-01-02 15:04")}
	if info.IsDir() {
		e.Name += "/"
	} else {
		e.Size = strconv.FormatInt(info.Size(), 10)
	}
	e.Link = (&url.URL{Path: e.Name}).String()
	return e
}
