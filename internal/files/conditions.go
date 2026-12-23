package files

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thirathawat/file-server/internal/http1"
)

// version identifies the content of a file at one moment.
type version struct {
	// tag is a strong entity tag.
	tag string
	// modified is in UTC, in whole seconds like the times in fields.
	modified time.Time
}

func newVersion(info fs.FileInfo) version {
	return version{
		tag:      fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size()),
		modified: info.ModTime().UTC().Truncate(time.Second),
	}
}

// compressed returns the version of the compressed content, which needs its own tag.
func (v version) compressed() version {
	v.tag = strings.TrimSuffix(v.tag, `"`) + `-gzip"`
	return v
}

// lastModified returns the value of the Last-Modified field, which can't be a time in
// the future.
func (v version) lastModified() string {
	modified := v.modified
	if now := time.Now().UTC(); modified.After(now) {
		modified = now
	}
	return modified.Format(http1.TimeFormat)
}

// evaluateConditions evaluates the conditions of a GET or HEAD request in the order
// that RFC 9110 section 13.2.2 defines. It returns StatusOK, StatusNotModified, or
// StatusPreconditionFailed.
func (v version) evaluateConditions(req *http1.Request) http1.Status {
	if !v.isExpected(req) {
		return http1.StatusPreconditionFailed
	}
	if v.isKnown(req) {
		return http1.StatusNotModified
	}
	since, ok := timeField(req, "If-Modified-Since")
	if ok && len(req.Header.Values("If-None-Match")) == 0 && !v.modified.After(since) {
		return http1.StatusNotModified
	}
	return http1.StatusOK
}

// allowsUpload reports whether the conditions of a PUT request allow it to replace the
// file that old describes, or to create one if old is nil.
func allowsUpload(req *http1.Request, old fs.FileInfo) bool {
	if old == nil {
		return len(req.Header.Values("If-Match")) == 0
	}
	// The client can have the tag of either content.
	current := newVersion(old)
	compressed := current.compressed()
	return (current.isExpected(req) || compressed.isExpected(req)) && !current.isKnown(req) && !compressed.isKnown(req)
}

// isExpected reports whether v is a version that req accepts in If-Match, or else in
// If-Unmodified-Since.
func (v version) isExpected(req *http1.Request) bool {
	if values := req.Header.Values("If-Match"); len(values) > 0 {
		return slices.ContainsFunc(entityTags(values), func(tag string) bool { return tag == v.tag || tag == "*" })
	}
	since, ok := timeField(req, "If-Unmodified-Since")
	return !ok || !v.modified.After(since)
}

// isKnown reports whether If-None-Match has the tag of v.
func (v version) isKnown(req *http1.Request) bool {
	return slices.ContainsFunc(entityTags(req.Header.Values("If-None-Match")), func(tag string) bool {
		return strings.TrimPrefix(tag, "W/") == v.tag || tag == "*"
	})
}

var entityTag = regexp.MustCompile(`(W/)?"[^"]*"|\*`)

// entityTags returns the tags in the values of a field, or "*", which matches any tag.
func entityTags(values []string) []string {
	return entityTag.FindAllString(strings.Join(values, ","), -1)
}

// timeField returns the time in a field. If ok is false, the condition doesn't count.
func timeField(req *http1.Request, name string) (value time.Time, ok bool) {
	values := req.Header.Values(name)
	if len(values) != 1 {
		return time.Time{}, false
	}
	value, err := http1.ParseTime(values[0])
	return value, err == nil
}

// byteRange is a part of a file.
type byteRange struct {
	start, length int64
}

// requestedRange returns the part of a file that req asks for. Its length is 0 if the
// file, which has size bytes, ends before it. If ok is false, the response has the
// whole file. That's the case if req has no range, an invalid one, or several, if it
// asks for a part of another version, and if it isn't a GET request. It's also the
// case for an empty file, which has no part that a range could describe.
func requestedRange(req *http1.Request, current version, size int64) (part byteRange, ok bool) {
	values := req.Header.Values("Range")
	if req.Method != "GET" || len(values) != 1 || size == 0 {
		return byteRange{}, false
	}
	// A time in If-Range doesn't prove that the version is the same, because a file can
	// change twice in a second.
	if known := req.Header.Values("If-Range"); len(known) > 0 && !slices.Equal(known, []string{current.tag}) {
		return byteRange{}, false
	}
	unit, spec, _ := strings.Cut(values[0], "=")
	first, last, ok := strings.Cut(spec, "-")
	if !ok || !strings.EqualFold(unit, "bytes") {
		return byteRange{}, false
	}
	if first == "" {
		length, err := parseOffset(last)
		length = min(length, size)
		return byteRange{start: size - length, length: length}, err == nil
	}
	start, err := parseOffset(first)
	if err != nil {
		return byteRange{}, false
	}
	end := size - 1
	if last != "" {
		requested, err := parseOffset(last)
		if err != nil || requested < start {
			return byteRange{}, false
		}
		end = min(end, requested)
	}
	return byteRange{start: start, length: max(0, end-start+1)}, true
}

func parseOffset(digits string) (int64, error) {
	offset, err := strconv.ParseUint(digits, 10, 63)
	return int64(offset), err
}
