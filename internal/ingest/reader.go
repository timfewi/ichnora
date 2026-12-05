package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"
)

// Cursor is the durable position in one native transcript file.
type Cursor struct {
	Path      string
	Device    int64
	Inode     int64
	Offset    int64
	LineNo    int64
	Malformed int64
	Oversized int64
	Rotations int64
	State     State
	// Skipping is set while discarding an oversized unterminated line.
	Skipping bool
}

type persisted struct {
	State
	Skipping bool `json:"skipping,omitempty"`
}

// StateJSON serializes adapter state for the cursor row.
func (c *Cursor) StateJSON() string {
	b, _ := json.Marshal(persisted{c.State, c.Skipping})
	return string(b)
}

// LoadState restores adapter state from the cursor row.
func (c *Cursor) LoadState(s string) {
	var p persisted
	if json.Unmarshal([]byte(s), &p) == nil {
		c.State, c.Skipping = p.State, p.Skipping
	}
}

// Line is one complete native line with its position.
type Line struct {
	No     int64
	Offset int64
	Data   []byte
}

// Increment reads complete lines after the cursor, with at most maxBytes plus
// one byte of lookahead. A trailing line without a newline stays unread because
// a live transcript may still be appending it.
func Increment(cur Cursor, maxBytes int64, maxLine int) ([]Line, Cursor, error) {
	return increment(cur, maxBytes, maxLine, false)
}

// IncrementFinal includes a final unterminated record when the file is stable
// through EOF. It is for explicit historical imports, not live collection.
func IncrementFinal(cur Cursor, maxBytes int64, maxLine int) ([]Line, Cursor, error) {
	return increment(cur, maxBytes, maxLine, true)
}

// increment caps lines and cannot let an oversized line prevent progress. A
// replaced or truncated file restarts from zero; event identities make the
// re-read idempotent.
func increment(cur Cursor, maxBytes int64, maxLine int, finishAtEOF bool) ([]Line, Cursor, error) {
	if maxBytes <= 0 || maxBytes >= int64(int(^uint(0)>>1)) || maxLine <= 0 {
		return nil, cur, errors.New("transcript read limits must be positive and fit in memory")
	}
	if int64(maxLine) > maxBytes {
		maxLine = int(maxBytes)
	}
	f, err := os.OpenFile(cur.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, cur, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, cur, err
	}
	if !st.Mode().IsRegular() {
		return nil, cur, errors.New("transcript is not a regular file")
	}
	next := cur
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		dev, ino := int64(sys.Dev), int64(sys.Ino)
		if (cur.Inode != 0 && (dev != cur.Device || ino != cur.Inode)) || st.Size() < cur.Offset {
			next.Rotations++
			next.Offset, next.LineNo, next.Skipping = 0, 0, false
		}
		next.Device, next.Inode = dev, ino
	}
	readStart := next.Offset
	if _, err := f.Seek(readStart, io.SeekStart); err != nil {
		return nil, cur, err
	}
	// The extra byte distinguishes a complete line exactly at the limit from
	// an oversized one; neither should keep the cursor stuck at its start.
	buf := make([]byte, int(maxBytes)+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, cur, err
	}
	buf = buf[:n]
	stableEOF := false
	if finishAtEOF && readStart+int64(n) >= st.Size() {
		after, statErr := f.Stat()
		stableEOF = statErr == nil && after.Size() == st.Size() && after.ModTime().Equal(st.ModTime())
	}
	var lines []Line
	pos := 0
	for pos < len(buf) {
		nl := bytes.IndexByte(buf[pos:], '\n')
		if nl < 0 {
			if next.Skipping || len(buf)-pos > maxLine {
				// An oversized line still being written: discard it up to its newline.
				if !next.Skipping {
					next.Oversized++
				}
				next.Skipping = true
				pos = len(buf)
			} else if stableEOF && len(buf) > pos {
				data := buf[pos:]
				start := readStart + int64(pos)
				next.LineNo++
				if len(data) > maxLine {
					next.Oversized++
				} else if len(bytes.TrimSpace(data)) > 0 {
					lines = append(lines, Line{No: next.LineNo, Offset: start, Data: data})
				}
				pos = len(buf)
			}
			break
		}
		data := buf[pos : pos+nl]
		start := next.Offset + int64(pos)
		pos += nl + 1
		next.LineNo++
		if next.Skipping {
			next.Skipping = false
			continue
		}
		if len(data) > maxLine {
			next.Oversized++
			continue
		}
		if len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		lines = append(lines, Line{No: next.LineNo, Offset: start, Data: data})
	}
	next.Offset += int64(pos)
	return lines, next, nil
}
