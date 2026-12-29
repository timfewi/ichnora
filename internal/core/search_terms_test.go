package core

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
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
		{"retry_limit retry_limit_max timeout", "", "retry_limit_max", 0, 1},
		{"retry_limit_max retry_limit timeout", "", "retry_limit_max", 0, 1},
		{"retry_limit retry_limit_max timeout", "", "retry_limit below retry_limit_max", 0, 2},
		{"retry limit timeout", "", "set retry_limit", 0, 2},
		{"timeout limit retry", "", "set retry_limit", 0, 2},
		{"___", "___", "", 0, 0},
		{"gateway unavailable timeout", "See [unavailable]", "gateway [unavailable]", 0, 1},
		{"gateway unavailable timeout", "", "gateway unavailable", 0, 2},
		{"pump_limit", "", "pump [unavailable] limit", 0, 0},
		{"__new__", "", "__new__port[unavailable] and [unavailable]port__new__", 0, 0},
		{"__new__", "", "__new__[unavailable]", 0, 0},
		{"port gateway", "", "x\u0378port and gateway", 0, 1},
		{"\U0010FFFF \U0010FFFF\U0010FFFF\U0010FFFF\U0010FFFF", "", "It follows [unavailable]", 0, 0},
		{"port gateway", "", "port[unavailable] and [unavailable]gateway", 0, 0},
		{"port gateway", "", "port_[unavailable], [unavailable] gateway", 0, 2},
		{"unavailable", "", "The state is [UNAVAILABLE]", 0, 1},
		{"unavailable", "", "The state is [Unávailable]", 0, 1},
		{"echo_echo echo timeout", "", "echo echo echo", 0, 1},
		{"echo_echo echo timeout", "", "echo_echo", 0, 1},
		{"limit_in limits_out timeout", "", "limit_in limits_out", 0, 2},
		{"limits_out limit_in timeout", "", "limit_in limits_out", 0, 2},
		{"limits_in limits timeout", "", "limits in limits", 0, 1},
		{"retry_after retry timeout", "", "retry after retry", 0, 1},
		{"__new__", "", "Override __new__ first", 0, 1},
		{"__new__", "", "A new file", 0, 0},
		{"new", "", "Override __new__ first", 0, 0},
		{"in_use in_us timeout", "", "in_use in_us", 0, 2},
		{"retry_limits", "", "Set retry_limit first", 0, 0},  // a different name
		{"in_use in_use_flag flag", "", "in_use flag", 0, 2}, // both are query words
		{"gateway [unavailable] timeout", "", "gateway unavailable", 0, 1},
		{"ΦΩΣ", "φως", "", 1, 1},
		{"hop", "hộp", "", 1, 1},
		{"hộp", "ho\u0323\u0302p", "", 1, 1},
		{"to_be", "To be or not to be", "", 0, 0},
		{"to_be", "", "Set TO_BE first", 0, 1},
		{"to_be", "To be auto_begin", "", 0, 0},
		{"to_be gateway timeout", "", "To be a gateway with auto_begin", 0, 1},
		{"to__be to_be", "", "Set to_be first", 0, 1},
		{"to_be to__be", "", "Set to_be first", 0, 1},
		{"in_use in_use_flag timeout", "", "in_use flag", 0, 1},
		{"in_use_flag in_use timeout", "", "in_use flag", 0, 1},
		{"in_use in_use_flag timeout", "", "in_use_flag", 0, 1},
		{"in_use in_use_flag timeout", "", "in_use or in_use_flag", 0, 2},
		{"to_be pump_limit", "", "pump to_be limit", 0, 1},
		{"to_be to__be", "", "Set to_be, not to__be", 0, 2},
		{"Widget42", "", "Widget and Widget4", 0, 0},
		{"Widget", "", "Widget42", 0, 0},
		{"Widget42", "", "both widget42s", 0, 1},
		{"man", "man pages", "", 1, 1},
		{"dir", "dir command", "", 1, 1},
		{"GET", "Retry GET requests", "", 1, 1},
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

func TestSequencesStayWithinOneField(t *testing.T) {
	terms := parseTerms("gateway clm_0123456789abcdef01234567 timeout")
	if inTitle, total := terms.hits("gateway clm", "0123456789abcdef01234567 clm", "0123456789abcdef01234567"); inTitle != 1 || total != 1 {
		t.Fatalf("got %d of %d hits", inTitle, total)
	}
}

func TestFoldingMatchesIndex(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE VIRTUAL TABLE letters USING fts5(letter, tokenize = 'unicode61 remove_diacritics 2');
		CREATE VIRTUAL TABLE folded USING fts5vocab(letters, 'instance')`); err != nil {
		t.Fatal(err)
	}
	for r := rune(utf8.RuneSelf); r <= 0x1ffff; r++ {
		if unicode.IsLetter(r) {
			if _, err := db.Exec(`INSERT INTO letters (rowid, letter) VALUES (?, ?)`, r, string(r)); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := db.Query(`SELECT doc, term FROM folded`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var letter rune
		var want string
		if err := rows.Scan(&letter, &want); err != nil {
			t.Fatal(err)
		}
		if want == string(letter) {
			continue // already folded, or newer than the tokenizer
		}
		n++
		if got := foldText(string(letter)); got != want {
			t.Errorf("%c folds to %q, want %q", letter, got, want)
		}
	}
	if err := rows.Err(); err != nil || n < 400 {
		t.Fatalf("checked %d letters: %v", n, err)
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
	// Any word finds itself. The number keeps the rows apart.
	for _, table := range []*unicode.RangeTable{unicode.L, unicode.M} {
		for r := rune(0); r <= unicode.MaxRune; r++ {
			if !unicode.Is(table, r) {
				continue
			}
			word := fmt.Sprintf("%c%dxa%cport", r, r, r)
			// These large scripts have no case or marks, so test them in groups.
			for first := r; unicode.In(first, unicode.Han, unicode.Hangul) && r-first < 31 && unicode.Is(table, r+1); r++ {
				word += string(r + 1)
			}
			terms := parseTerms(word)
			if _, hits := terms.hits("", word); hits != 1 || len(terms.list) != 1 {
				t.Errorf("%U: %d hits for %d terms", r, hits, len(terms.list))
			}
			if _, err := db.Exec(`INSERT INTO words VALUES (?)`, word); err != nil {
				t.Fatal(err)
			}
			var found bool
			if err := db.QueryRow(`SELECT count(*) > 0 FROM words WHERE words MATCH ? AND word = ?`, terms.match(), word).Scan(&found); err != nil || !found {
				t.Errorf("%U: %s does not select the same word: %v", r, terms.match(), err)
			}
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

func TestFollowupKeepsOtherSpellingsOfThePlaceholder(t *testing.T) {
	if got := expandRecallQuery("Why [UNAVAILABLE] or [unavailable]?", "gateway"); got != "unavailable" {
		t.Errorf("got %q", got)
	}
	if got := expandRecallQuery("Is it [unavailable]?", "gateway"); got != "" {
		t.Errorf("got %q", got)
	}
}
