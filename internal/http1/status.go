package http1

import "strconv"

// Status is the status code of a response.
type Status int

// The statuses that the server sends.
const (
	StatusOK                      Status = 200
	StatusNoContent               Status = 204
	StatusNotModified             Status = 304
	StatusBadRequest              Status = 400
	StatusNotFound                Status = 404
	StatusURITooLong              Status = 414
	StatusHeaderFieldsTooLarge    Status = 431
	StatusNotImplemented          Status = 501
	StatusHTTPVersionNotSupported Status = 505
)

var reasons = map[Status]string{
	StatusOK:                      "OK",
	StatusNoContent:               "No Content",
	StatusNotModified:             "Not Modified",
	StatusBadRequest:              "Bad Request",
	StatusNotFound:                "Not Found",
	StatusURITooLong:              "URI Too Long",
	StatusHeaderFieldsTooLarge:    "Request Header Fields Too Large",
	StatusNotImplemented:          "Not Implemented",
	StatusHTTPVersionNotSupported: "HTTP Version Not Supported",
}

// String returns the code and its meaning, such as "404 Not Found".
func (s Status) String() string {
	return strconv.Itoa(int(s)) + " " + reasons[s]
}

// allowsContent reports whether a response with this status can have content.
func (s Status) allowsContent() bool {
	return s != StatusNoContent && s != StatusNotModified
}
