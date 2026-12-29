package core

import (
	"database/sql"
	"strings"
	"testing"
)

func TestTermHits(t *testing.T) {
	for _, tc := range []struct {
		query, title, text string
		inTitle, total     int
	}{
		{"backup restore", "Restored backups", "The restore of a backup", 2, 2},
		{"backup restore", "Nightly backups", "A restore checks them", 1, 2},
		// Common words match nothing on either side.
		{"the and what", "The end", "and what of it", 0, 0},
		{"theme", "", "They handed it to them", 0, 0},
		// One word answers one term, however often it occurs.
		{"alpha alphabet gamma", "", "alphabet, alphabet and alphabets", 0, 1},
		{"calculator calculation tax", "", "calculate twice, calculated once", 0, 1},
		{"alpha alphabet gamma", "", "alpha and alphabet", 0, 2},
		{"calculator calculation tax", "", "calculate the calculator", 0, 2},
		{"calculation calculator tax", "", "calculate the calculator", 0, 2},
		{"retry_limit retry timeout", "", "set retry_limit", 0, 1},
		{"retry retry_limit timeout", "", "retry until retry_limit", 0, 2},
		{"I don't know, isn't it", "Don't", "we don't and it isn't", 0, 0},
		// The parts of an identifier stay together.
		{"pump_pressure_limit", "", "Set PUMP_PRESSURE_LIMIT first", 0, 1},
		{"pump_pressure_limit", "", "the pump pressure limit", 0, 1},
		{"pump_pressure_limit", "", "limit the pressure of the pump", 0, 0},
		{"gateway clm_0123456789abcdef01234567", "gateway", "clm_example 0123456789abcdef01234567", 1, 1},
		{"Zürich", "", "zurich", 0, 1},
	} {
		if inTitle, total := parseTerms(tc.query).hits(tc.title, tc.text); inTitle != tc.inTitle || total != tc.total {
			t.Errorf("%q in %q, %q: got %d of %d hits, want %d of %d", tc.query, tc.title, tc.text, inTitle, total, tc.inTitle, tc.total)
		}
	}
}

// The index must offer every claim that hits would count, in both directions.
func TestIndexCoversWordMatches(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE VIRTUAL TABLE words USING fts5(word, tokenize = 'unicode61 remove_diacritics 2')`); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(`buy buyer buyers buying bed beds db dbs go api apis run runs runner scan scanner scanners scanned
		archive archived archival archives archiving calculate calculated calculation calculations calculator
		schedule scheduler schedules scheduling inter internal international internationalize migrate migration migrations
		alpha alphabet token tokens tokenizer rückgabe rückgaben größe größen straße straßen öl öle проверка проверки проверкой
		port ports porting report reports reported class classes process processes retry_limit retry limit`)
	words = append(words, "x\ue000port", "\ue000")
	for _, word := range words {
		if _, err := db.Exec(`INSERT INTO words VALUES (?)`, word); err != nil {
			t.Fatal(err)
		}
	}
	matched := 0
	for _, query := range words {
		terms := parseTerms(query)
		for _, word := range words {
			if _, hits := terms.hits("", word); hits == 0 {
				continue
			}
			matched++
			var found bool
			if err := db.QueryRow(`SELECT count(*) > 0 FROM words WHERE words MATCH ? AND word = ?`, terms.match(), word).Scan(&found); err != nil {
				t.Fatal(err)
			}
			if !found {
				t.Errorf("query %q counts %q, but %s does not select it", query, word, terms.match())
			}
		}
	}
	if matched <= len(words) {
		t.Fatalf("only %d pairs matched", matched)
	}
}
