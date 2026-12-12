package policy

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Keep the byte count fixed to separate traversal and content costs.
func BenchmarkTreeObservation(b *testing.B) {
	for _, files := range []int{1, 32, 1024} {
		b.Run(fmt.Sprintf("%d-files", files), func(b *testing.B) {
			root := b.TempDir()
			dir := filepath.Join(root, "src")
			if err := os.Mkdir(dir, 0700); err != nil {
				b.Fatal(err)
			}
			const total = 2 << 20
			payload := bytes.Repeat([]byte("x"), total/files)
			for i := range files {
				name := filepath.Join(dir, fmt.Sprintf("part%d.go", i))
				if err := os.WriteFile(name, payload, 0600); err != nil {
					b.Fatal(err)
				}
			}
			p := New([]string{root}, "")
			read := func() Reading { return p.Observe(b.Context(), root, "src", "tree") }
			want := read()
			if want.Status != "ok" || want.Bytes != total {
				b.Fatal(want)
			}
			b.ReportAllocs()
			b.SetBytes(total)
			for b.Loop() {
				if got := read(); got != want {
					b.Fatal(got)
				}
			}
		})
	}
}
