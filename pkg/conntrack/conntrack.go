package conntrack

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"go.uber.org/zap"

	"github.com/JulienBalestra/dry/pkg/fnv"
)

const (
	ProtocolTCP      = "tcp"
	StateEstablished = "ESTABLISHED"

	ProtocolUDP = "udp"

	ProtocolICMP = "icmp"

	ProtocolUnknown = "unknown"

	StateUnreplied = "UNREPLIED"
	StateReplied   = "REPLIED"
)

var (
	unRepliedBytes = []byte("[UNREPLIED]")

	errQuadruplet = errors.New("invalid conntrack quadruplet fields")
	errTraffic    = errors.New("invalid conntrack traffic fields")
	errAddress    = errors.New("invalid conntrack address field")
)

type Quad struct {
	Source     string
	SourcePort int

	Destination     string
	DestinationPort int
}

func (q *Quad) Hash() uint64 {
	h := fnv.NewHash()

	h = fnv.AddString(h, q.Source)
	h = fnv.Add(h, uint64(q.SourcePort))

	h = fnv.AddString(h, q.Destination)
	h = fnv.Add(h, uint64(q.DestinationPort))
	return h
}

type Track struct {
	Quad *Quad

	Bytes   float64
	Packets float64
}

func (t *Track) Hash() uint64 {
	return t.Quad.Hash()
}

type Record struct {
	From *Track
	To   *Track

	Deadline time.Time
	Protocol string
	State    string
}

func (r *Record) Hash() uint64 {
	h := fnv.NewHash()
	h = fnv.AddString(h, r.Protocol)
	h = fnv.AddString(h, r.State)
	h = fnv.Add(h, r.From.Hash())
	h = fnv.Add(h, r.To.Hash())
	return h
}

func newRecord() *Record {
	return &Record{
		From: &Track{Quad: &Quad{}},
		To:   &Track{Quad: &Quad{}},
	}
}

// clone returns a deep copy of r.
func (r *Record) clone() *Record {
	c := newRecord()
	*c.From.Quad, *c.To.Quad = *r.From.Quad, *r.To.Quad
	c.From.Bytes, c.From.Packets = r.From.Bytes, r.From.Packets
	c.To.Bytes, c.To.Packets = r.To.Bytes, r.To.Packets
	c.Deadline, c.Protocol, c.State = r.Deadline, r.Protocol, r.State
	return c
}

// reset zeroes r, keeping its tracks and quads.
func (r *Record) reset() {
	*r.From.Quad, *r.To.Quad = Quad{}, Quad{}
	r.From.Bytes, r.From.Packets = 0, 0
	r.To.Bytes, r.To.Packets = 0, 0
	r.Deadline, r.Protocol, r.State = time.Time{}, "", ""
}

// address returns the address of a "src=" or "dst=" field.
func address(field []byte) (string, error) {
	if len(field) <= 4 {
		return "", errAddress
	}
	return string(field[4:]), nil
}

func parseQuadruplet(q *Quad, srcIPIndex int, line [][]byte) error {
	if srcIPIndex+3 >= len(line) ||
		len(line[srcIPIndex]) <= 4 || len(line[srcIPIndex+1]) <= 4 ||
		len(line[srcIPIndex+2]) <= 6 || len(line[srcIPIndex+3]) <= 6 {
		return errQuadruplet
	}
	var err error
	q.SourcePort, err = strconv.Atoi(string(line[srcIPIndex+2][6:]))
	if err != nil {
		return err
	}
	q.DestinationPort, err = strconv.Atoi(string(line[srcIPIndex+3][6:]))
	if err != nil {
		return err
	}
	q.Source = string(line[srcIPIndex][4:])
	q.Destination = string(line[srcIPIndex+1][4:])
	return nil
}

// parseAddresses fills the source and destination of a quadruplet without ports, like icmp.
func parseAddresses(q *Quad, srcIPIndex int, line [][]byte) error {
	if srcIPIndex+1 >= len(line) {
		return errQuadruplet
	}
	var err error
	q.Source, err = address(line[srcIPIndex])
	if err != nil {
		return err
	}
	q.Destination, err = address(line[srcIPIndex+1])
	return err
}

func parseTraffic(t *Track, packetsIndex int, line [][]byte) error {
	if packetsIndex+1 >= len(line) {
		return errTraffic
	}
	packets, bytes := line[packetsIndex], line[packetsIndex+1]
	if len(packets) <= 8 || len(bytes) <= 6 {
		return errTraffic
	}
	var err error
	t.Packets, err = strconv.ParseFloat(string(packets[8:]), 64)
	if err != nil {
		return err
	}
	t.Bytes, err = strconv.ParseFloat(string(bytes[6:]), 64)
	return err
}

// isUnreplied reports if the field at index is "[UNREPLIED]".
func isUnreplied(line [][]byte, index int) bool {
	return index < len(line) && bytes.Equal(line[index], unRepliedBytes)
}

// intern returns the constant string equal to b, avoiding an allocation for the common protocols and states.
func intern(b []byte) string {
	switch string(b) {
	case ProtocolTCP:
		return ProtocolTCP
	case ProtocolUDP:
		return ProtocolUDP
	case ProtocolICMP:
		return ProtocolICMP
	case ProtocolUnknown:
		return ProtocolUnknown
	case StateEstablished:
		return StateEstablished
	case "TIME_WAIT":
		return "TIME_WAIT"
	case "SYN_SENT":
		return "SYN_SENT"
	case "SYN_RECV":
		return "SYN_RECV"
	case "FIN_WAIT":
		return "FIN_WAIT"
	case "CLOSE_WAIT":
		return "CLOSE_WAIT"
	case "LAST_ACK":
		return "LAST_ACK"
	case "CLOSE":
		return "CLOSE"
	}
	return string(b)
}

// appendFields appends the space separated fields of line to dst[:0], like bytes.Fields without allocating.
func appendFields(dst [][]byte, line []byte) [][]byte {
	dst = dst[:0]
	start := -1
	for i, c := range line {
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if start >= 0 {
				dst = append(dst, line[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		dst = append(dst, line[start:])
	}
	return dst
}

func parseRecordFromLine(line []byte) (*Record, error) {
	r := newRecord()
	err := parseRecord(r, appendFields(nil, line), time.Now())
	if err != nil {
		return nil, err
	}
	return r, nil
}

// parseRecord fills r with the fields of a conntrack line:
//
//	tcp      6 120 SYN_SENT src=192.168.1.114 dst=54.87.184.7 sport=50691 dport=443 packets=1 bytes=48 [UNREPLIED] src=...
//	udp      17 15 src=127.0.0.1 dst=127.0.0.1 sport=51251 dport=53 packets=1 bytes=60 src=...
//	^proto   ^number ^ttl
func parseRecord(r *Record, fields [][]byte, now time.Time) error {
	r.reset()
	if len(fields) < 4 {
		return fmt.Errorf("invalid conntrack line: %d fields", len(fields))
	}
	ttl, err := strconv.Atoi(string(fields[2]))
	if err != nil {
		return err
	}
	r.Deadline = now.Add(time.Duration(ttl) * time.Second)
	r.Protocol, fields = intern(fields[0]), fields[3:]
	switch r.Protocol {
	case ProtocolTCP:
		r.State = intern(fields[0])
		err = parseQuadruplet(r.From.Quad, 1, fields)
		if err != nil {
			return err
		}
		err = parseTraffic(r.From, 5, fields)
		if err != nil {
			return err
		}
		if isUnreplied(fields, 7) {
			return parseQuadruplet(r.To.Quad, 8, fields)
		}
		err = parseQuadruplet(r.To.Quad, 7, fields)
		if err != nil {
			return err
		}
		return parseTraffic(r.To, 11, fields)

	case ProtocolUDP:
		err = parseQuadruplet(r.From.Quad, 0, fields)
		if err != nil {
			return err
		}
		err = parseTraffic(r.From, 4, fields)
		if err != nil {
			return err
		}
		if isUnreplied(fields, 6) {
			r.State = StateUnreplied
			return parseQuadruplet(r.To.Quad, 7, fields)
		}
		r.State = StateReplied
		err = parseQuadruplet(r.To.Quad, 6, fields)
		if err != nil {
			return err
		}
		return parseTraffic(r.To, 10, fields)

	case ProtocolICMP:
		err = parseAddresses(r.From.Quad, 0, fields)
		if err != nil {
			return err
		}
		err = parseTraffic(r.From, 5, fields)
		if err != nil {
			return err
		}
		if isUnreplied(fields, 7) {
			r.State = StateUnreplied
			return parseAddresses(r.To.Quad, 8, fields)
		}
		r.State = StateReplied
		err = parseAddresses(r.To.Quad, 7, fields)
		if err != nil {
			return err
		}
		return parseTraffic(r.To, 12, fields)

	case ProtocolUnknown:
		err = parseAddresses(r.From.Quad, 0, fields)
		if err != nil {
			return err
		}
		err = parseTraffic(r.From, 2, fields)
		if err != nil {
			return err
		}
		if isUnreplied(fields, 4) {
			r.State = StateUnreplied
			return parseAddresses(r.To.Quad, 5, fields)
		}
		r.State = StateReplied
		err = parseAddresses(r.To.Quad, 4, fields)
		if err != nil {
			return err
		}
		return parseTraffic(r.To, 6, fields)
	}
	return fmt.Errorf("invalid protocol: %q", r.Protocol)
}

// ForEachRecord calls fn with each record of conntrackFile, in the file order.
// The record is reused for the next line: fn must not retain it, nor its tracks and quads.
// Lines that fail to parse are logged and skipped.
func ForEachRecord(conntrackFile string, fn func(*Record)) error {
	file, err := os.Open(conntrackFile)
	if err != nil {
		return err
	}
	defer file.Close()

	now := time.Now()
	record := newRecord()
	var fields [][]byte
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Bytes()
		fields = appendFields(fields, line)
		if len(fields) == 0 {
			continue
		}
		err = parseRecord(record, fields, now)
		if err != nil {
			zap.L().Error("failed to parse conntrack record", zap.ByteString("line", line), zap.Error(err))
			continue
		}
		fn(record)
	}
	return scanner.Err()
}

func GetConntrackRecords(conntrackFile string) (map[uint64]*Record, time.Time, error) {
	closestDeadline := time.Now().Add(time.Hour * 48)
	records := make(map[uint64]*Record)
	err := ForEachRecord(conntrackFile, func(r *Record) {
		record := r.clone()
		records[record.Hash()] = record
		if record.Deadline.Before(closestDeadline) {
			closestDeadline = record.Deadline
		}
	})
	return records, closestDeadline, err
}
