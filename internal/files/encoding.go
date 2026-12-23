package files

import (
	"compress/gzip"
	"fmt"
	"io"
	"mime"
	"strconv"
	"strings"

	"github.com/thirathawat/file-server/internal/http1"
)

// isCompressible reports whether files of a type become much smaller with gzip.
func isCompressible(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch mediaType {
	case "application/javascript", "application/json", "application/wasm", "application/xml":
		return true
	}
	return strings.HasPrefix(mediaType, "text/") || strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

// prefersGzip reports whether a client accepts gzip, and doesn't prefer content
// without an encoding.
func prefersGzip(req *http1.Request) bool {
	weights := map[string]float64{}
	for _, value := range req.Header.Values("Accept-Encoding") {
		for item := range strings.SplitSeq(value, ",") {
			name, parameter, hasParameter := strings.Cut(item, ";")
			weight := 1.0
			if hasParameter {
				weight = parseWeight(parameter)
			}
			weights[strings.ToLower(strings.Trim(name, " \t"))] = weight
		}
	}
	for _, name := range []string{"gzip", "x-gzip", "*"} {
		if weight, ok := weights[name]; ok {
			return weight > 0 && weight >= weights["identity"]
		}
	}
	return false
}

// parseWeight parses a parameter such as "q=0.5". An invalid one has the weight 0.
func parseWeight(parameter string) float64 {
	name, value, _ := strings.Cut(strings.Trim(parameter, " \t"), "=")
	weight, err := strconv.ParseFloat(value, 64)
	if err != nil || !strings.EqualFold(name, "q") || !(weight >= 0 && weight <= 1) {
		return 0
	}
	return weight
}

// gzipContent is the compressed content of a file.
type gzipContent struct {
	fileContent
}

// Length implements http1.Content.
func (*gzipContent) Length() int64 {
	return -1
}

// WriteTo implements http1.Content. It returns the size before the compression.
func (c *gzipContent) WriteTo(w io.Writer) (int64, error) {
	compressor := gzip.NewWriter(w)
	n, err := c.fileContent.WriteTo(compressor)
	if err != nil {
		return n, err
	}
	// The client can't notice this, because it doesn't know the length.
	if n != c.sent.length {
		return n, fmt.Errorf("file shrank to %d bytes from %d: %w", n, c.sent.length, io.ErrUnexpectedEOF)
	}
	return n, compressor.Close()
}
