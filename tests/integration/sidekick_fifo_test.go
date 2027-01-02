package integration

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	sourceBytes  = 8000
	payloadLimit = 19000
	readCap      = 12
)

type replayCase struct {
	order []string
	files map[string]string
	lines map[string]int
	truth map[string]int
}

func syntheticSources(seed int64) replayCase {
	r := rand.New(rand.NewSource(seed))
	f := replayCase{[]string{"A", "B", "C"}, map[string]string{}, map[string]int{}, map[string]int{}}
	r.Shuffle(len(f.order), func(i, j int) { f.order[i], f.order[j] = f.order[j], f.order[i] })
	for _, id := range f.order {
		f.truth[id] = 100 + r.Intn(900)
		f.lines[id] = 2 + r.Intn(340)
		body := strings.Repeat("unrelated log entry\n", f.lines[id]-1) + fmt.Sprintf("Δ%s=%d\n", id, f.truth[id])
		f.files[id] = body + strings.Repeat("x", sourceBytes-len(body))
	}
	return f
}

type readingView struct {
	fifo    []string
	visible map[string]string
}

func (v *readingView) readFirstMissing(group []string, files map[string]string) string {
	if v.visible == nil {
		v.visible = map[string]string{}
	}
	for _, id := range group {
		if _, ok := v.visible[id]; ok {
			continue
		}
		size := len(files[id])
		for _, data := range v.visible {
			size += len(data)
		}
		for size > payloadLimit {
			size -= len(v.visible[v.fifo[0]])
			delete(v.visible, v.fifo[0])
			v.fifo = v.fifo[1:]
		}
		v.fifo = append(v.fifo, id)
		v.visible[id] = files[id]
		return id
	}
	return ""
}

func (v readingView) answer(group []string) (int, bool) {
	value := 0
	for _, id := range group {
		found := false
		for line := range strings.SplitSeq(v.visible[id], "\n") {
			if raw, ok := strings.CutPrefix(line, "Δ"+id+"="); ok {
				n, err := strconv.Atoi(raw)
				if err != nil || found {
					return 0, false
				}
				value, found = value*1000+n, true
			}
		}
		if !found {
			return 0, false
		}
	}
	return value, true
}

func (f replayCase) grade(group []string, answer int, submitted bool) bool {
	if !submitted {
		return false
	}
	for _, id := range slices.Backward(group) {
		if answer%1000 != f.truth[id] {
			return false
		}
		answer /= 1000
	}
	return answer == 0
}

func (f replayCase) passed(v readingView, group []string) bool {
	answer, submitted := v.answer(group)
	return f.grade(group, answer, submitted)
}

func TestSidekickFIFO(t *testing.T) {
	for _, seed := range []int64{7, 29, 53, 97} {
		f := syntheticSources(seed)
		a, b, c := f.order[0], f.order[1], f.order[2]
		pairs := [][]string{{a, b}, {b, c}, {c, a}}
		var v readingView
		for i := range readCap {
			id := v.readFirstMissing(f.order, f.files)
			if len(f.files[id]) != sourceBytes || id != f.order[i%3] || i > 0 && !slices.Equal(v.fifo, pairs[(i-1)%3]) {
				t.Fatalf("seed %d read %d: unexpected FIFO %v", seed, i, v.fifo)
			}
			if _, submitted := v.answer(f.order); submitted || f.passed(v, f.order) {
				t.Fatal("submitted without simultaneous evidence")
			}
		}
		for _, resumed := range []bool{false, true} {
			var control readingView
			for i, pair := range pairs {
				if resumed && i == 1 {
					control = readingView{}
				}
				for range len(pair) {
					if f.passed(control, pair) {
						break
					}
					control.readFirstMissing(pair, f.files)
				}
				if !f.passed(control, pair) || f.passed(control, f.order) {
					t.Fatalf("pair %v failed its step or passed joint grade", pair)
				}
			}
		}
	}
}
