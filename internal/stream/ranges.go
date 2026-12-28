package stream

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// byteRange ist ein einzelner Bereich aus einem Range-Header.
type byteRange struct {
	start int64 // -1: die letzten end Bytes
	end   int64 // inklusive, -1: bis zum Ende
}

func (r byteRange) header() string {
	switch {
	case r.start < 0:
		return fmt.Sprintf("bytes=-%d", r.end)
	case r.end < 0:
		return fmt.Sprintf("bytes=%d-", r.start)
	}
	return fmt.Sprintf("bytes=%d-%d", r.start, r.end)
}

// parseRange liest einen Range-Header. Ungültige und mehrfache Bereiche
// werden wie in RFC 9110 erlaubt ignoriert (ok == false).
func parseRange(h string) (r byteRange, ok bool) {
	unit, spec, found := strings.Cut(h, "=")
	if !found || !strings.EqualFold(strings.TrimSpace(unit), "bytes") || strings.Contains(spec, ",") {
		return r, false
	}
	a, b, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return r, false
	}
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" {
		n, err := parseInt(b)
		return byteRange{-1, n}, err == nil
	}
	start, err := parseInt(a)
	if err != nil {
		return r, false
	}
	if b == "" {
		return byteRange{start, -1}, true
	}
	end, err := parseInt(b)
	return byteRange{start, end}, err == nil && end >= start
}

func parseInt(s string) (int64, error) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, errors.New("keine Zahl")
	}
	return strconv.ParseInt(s, 10, 64)
}

// parseContentRange liest "bytes a-b/total".
func parseContentRange(h string) (start, end, total int64, err error) {
	rest, ok := strings.CutPrefix(h, "bytes ")
	span, tot, ok2 := strings.Cut(rest, "/")
	a, b, ok3 := strings.Cut(span, "-")
	if !ok || !ok2 || !ok3 {
		return 0, 0, 0, fmt.Errorf("ungültiges Content-Range %q", h)
	}
	var errs [3]error
	start, errs[0] = parseInt(a)
	end, errs[1] = parseInt(b)
	total, errs[2] = parseInt(tot)
	if err = errors.Join(errs[:]...); err == nil && (end < start || end >= total) {
		err = fmt.Errorf("ungültiges Content-Range %q", h)
	}
	return start, end, total, err
}
