package collect

import (
	"os"
	"strings"
	"testing"
)

// FuzzParseLine guards the parser against panics on arbitrary JSONL input
// (agent protocol drift, corrupted files). Seeds are the checked-in testdata
// corpora plus hand-written edges. Run the exploration manually with
//   go test ./internal/collect -run '^$' -fuzz FuzzParseLine
// the plain `go test` run just replays the seeds.
func FuzzParseLine(f *testing.F) {
	// Seed with the checked-in transcripts, line by line.
	for _, fixture := range []string{kimiFixture, zcodeFixture} {
		b, err := os.ReadFile(fixture)
		if err != nil {
			f.Fatalf("read fixture %s: %v", fixture, err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				f.Add([]byte(line))
			}
		}
	}

	// Hand-written edges.
	f.Add([]byte(``))
	f.Add([]byte(`   `))
	f.Add([]byte(`not json at all`))
	f.Add([]byte(`{`))                                // truncated object
	f.Add([]byte(`{"type":"user","content":"trunc`)) // truncated JSON
	f.Add([]byte(`[]`))
	f.Add([]byte(`0`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"content":12345}`))                                  // wrong type
	f.Add([]byte(`{"content":"` + strings.Repeat("A", 1<<20) + `"}`))   // huge string
	f.Add([]byte(`{"type":"user","content":[["nested","array"]]}`))     // nested arrays in content
	f.Add([]byte(`{"message":{"message":{"content":"deep"}}}`))         // nested envelopes
	f.Add([]byte(`{"ts":` + strings.Repeat("9", 400) + `,"content":"x"}`)) // overflow-sized timestamp

	f.Fuzz(func(t *testing.T, data []byte) {
		m, ok := ParseLine(data)
		if !ok {
			return
		}
		// Invariants of every accepted message.
		if !validRole(m.Role) {
			t.Errorf("accepted line with invalid role %q: %.80q", m.Role, data)
		}
		if m.Content == "" {
			t.Errorf("accepted line with empty content: %.80q", data)
		}
	})
}
