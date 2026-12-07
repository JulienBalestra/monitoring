package datadog

import (
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/pkg/errors"
)

// appendSeries appends the JSON encoding of s to b, byte for byte like json.Marshal(s) for valid UTF-8:
// the fields in the struct order, with the same omitempty rules, string escaping and float formatting.
// Invalid UTF-8 is replaced with an escaped \ufffd, like the classic encoding/json (GOEXPERIMENT=nojsonv2):
// the encoding/json based on encoding/json/v2, the default of Go 1.27, writes U+FFFD as is. Both decode the same.
// Series has a fixed shape, so this skips the reflection of encoding/json, which took about half the CPU
// of a payload, and allocates nothing once b has grown.
// Like encoding/json, a NaN or infinite value returns an error.
func appendSeries(b []byte, s *metrics.Series) ([]byte, error) {
	var err error
	b = append(b, `{"metric":`...)
	b = appendString(b, s.Metric)

	b = append(b, `,"points":`...)
	if s.Points == nil {
		b = append(b, "null"...)
	} else {
		b = append(b, '[')
		for i, p := range s.Points {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, '[')
			b, err = appendFloat(b, p[0])
			if err != nil {
				return b, err
			}
			b = append(b, ',')
			b, err = appendFloat(b, p[1])
			if err != nil {
				return b, err
			}
			b = append(b, ']')
		}
		b = append(b, ']')
	}

	if s.Type != "" {
		b = append(b, `,"type":`...)
		b = appendString(b, s.Type)
	}
	if s.Interval != 0 {
		b = append(b, `,"interval":`...)
		b, err = appendFloat(b, s.Interval)
		if err != nil {
			return b, err
		}
	}

	b = append(b, `,"host":`...)
	b = appendString(b, s.Host)

	if len(s.Tags) > 0 {
		b = append(b, `,"tags":[`...)
		for i, tag := range s.Tags {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendString(b, tag)
		}
		b = append(b, ']')
	}
	return append(b, '}'), nil
}

// maxIntegerFloat bounds the integers appendFloat formats with strconv.AppendInt.
// Below 2^53 every integer is a float64, so its shortest representation has all its digits,
// like the 'f' format of encoding/json. 1e15 keeps a margin.
const maxIntegerFloat = 1e15

// appendFloat appends f like encoding/json: as if by the ES6 number to string conversion.
func appendFloat(b []byte, f float64) ([]byte, error) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return b, errors.New("json: unsupported value: " + strconv.FormatFloat(f, 'g', -1, 64))
	}
	// timestamps, intervals and most values are integers: AppendInt is several times cheaper than AppendFloat.
	// -0 is left to AppendFloat, which keeps its sign like encoding/json.
	if f == math.Trunc(f) && math.Abs(f) < maxIntegerFloat && (f != 0 || !math.Signbit(f)) {
		return strconv.AppendInt(b, int64(f), 10), nil
	}
	abs := math.Abs(f)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	b = strconv.AppendFloat(b, f, format, -1, 64)
	if format == 'e' {
		// clean up e-09 to e-9
		n := len(b)
		if n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return b, nil
}

const hex = "0123456789abcdef"

// htmlSafe reports the ASCII bytes appendString writes as they are,
// like the htmlSafeSet of encoding/json: json.Encoder escapes HTML by default.
var htmlSafe = func() (safe [utf8.RuneSelf]bool) {
	for c := ' '; c < utf8.RuneSelf; c++ {
		switch c {
		case '"', '\\', '<', '>', '&':
		default:
			safe[c] = true
		}
	}
	return safe
}()

// appendString appends the JSON string of s, escaped like encoding/json with HTML escaping:
// tags carry SSIDs, Bluetooth names and Prometheus label values, any text.
func appendString(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		if c := s[i]; c < utf8.RuneSelf {
			if htmlSafe[c] {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '\\', '"':
				b = append(b, '\\', c)
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				// the other bytes < 0x20, and <, > and &
				b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xF])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b = append(b, s[start:i]...)
			b = append(b, '\\', 'u', 'f', 'f', 'f', 'd')
			i += size
			start = i
			continue
		}
		// U+2028 LINE SEPARATOR and U+2029 PARAGRAPH SEPARATOR, escaped by encoding/json for JSONP
		if r == '\u2028' || r == '\u2029' {
			b = append(b, s[start:i]...)
			b = append(b, '\\', 'u', '2', '0', '2', hex[r&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
