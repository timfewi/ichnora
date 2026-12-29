package core

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxTerms = 32

var wordRE = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// commonWords name no topic. They select nothing unless a query has no others.
var commonWords = wordSet(`a about after again all also am an and any anything are as at be been before but by can
	could did do does everything explain for from get give had has have he her here him his how i if in into is it
	its just know let many may me more most my need new no not now of ok okay on one only or our out please she
	should show so some something such tell than thank thanks that the their them then there these they thing things
	think this those to too us use using very want was we were what when where which while who why will with would
	yes you your
	aber alle als am auch auf aus bei bis bitte da danke dann das dass dein dem den denn der des die diese dieser
	dieses dir doch du ein eine einem einen einer eines er es fur gibt haben hat hier ich ihr im ist ja jetzt kann
	kannst kein keine konnen mach machen mal man mehr mein mir mit muss nach nein nicht noch nochmal nun nur ob oder
	ohne schon sein sich sie sind soll uber um und uns vom von vor war warum weil weiter welche welchem welchen
	welcher welches wenn wer werden wie wieder wir wird wo zu zum zur`)

func wordSet(text string) map[string]bool {
	set := make(map[string]bool)
	for _, word := range strings.Fields(text) {
		set[word] = true
	}
	return set
}

// latinBase mirrors the diacritic folding of the FTS5 tokenizer.
var latinBase = func() map[rune]rune {
	base := make(map[rune]rune)
	for _, group := range strings.Fields(`aàáâãäåāăą cçćĉċč dď eèéêëēĕėęě gĝğġģ hĥ iìíîïĩīĭį jĵ kķ lĺļľ nñńņň
		oòóôõöōŏő rŕŗř sśŝşš tţť uùúûüũūŭůűų wŵ yýÿŷ zźżž`) {
		letters := []rune(group)
		for _, letter := range letters[1:] {
			base[letter] = letters[0]
		}
	}
	return base
}()

func foldText(text string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf {
			return r
		}
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		if base, found := latinBase[r]; found {
			return base
		}
		return r
	}, strings.ToLower(text))
}

var wordEndings = []string{"ing", "ed", "es", "er", "en", "e", "s"}

// stem removes inflections that English and German share closely enough to
// compare a question with a statement. Both sides use the same rule.
func stem(word string) string {
	for {
		base := word
		for _, ending := range wordEndings {
			if cut, found := strings.CutSuffix(word, ending); found && len(cut) >= 3 && !strings.HasSuffix(word, "ss") {
				base = cut
				break
			}
		}
		if base == word {
			return word
		}
		word = base
	}
}

// A stem of this length may match a longer derived form such as a noun.
const prefixStem = 5

func sameStem(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return a == b || len(a) >= prefixStem && len(b)-len(a) <= 5 && strings.HasPrefix(b, a)
}

// searchTerm holds the stems of one query word. An identifier with
// underscores has several and matches when all of them do.
type searchTerm struct {
	word  string
	stems []string
}

type searchTerms struct {
	list   []searchTerm
	need   int
	common bool
}

type matchLevel int

const (
	matchFull  matchLevel = iota // enough of the query
	matchTitle                   // too few terms, but one names the claim
	matchWord                    // a coincidence in the text
	matchNone
)

func (t searchTerms) level(hits, titleHits int) matchLevel {
	switch {
	case hits >= t.need:
		return matchFull
	case t.common || hits == 0:
		return matchNone
	case titleHits > 0:
		return matchTitle
	}
	return matchWord
}

func parseTerms(query string) searchTerms {
	var topic, common searchTerms
	seen := make(map[string]bool)
	for _, word := range wordRE.FindAllString(foldText(query), -1) {
		if utf8.RuneCountInString(word) > 64 {
			continue
		}
		term := searchTerm{word: word}
		for part := range strings.FieldsFuncSeq(word, wordBreak) {
			term.stems = append(term.stems, stem(part))
		}
		key := strings.Join(term.stems, "_")
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		into := &topic
		if commonWords[word] {
			into = &common
		}
		if len(into.list) < maxTerms {
			into.list = append(into.list, term)
		}
	}
	if len(topic.list) == 0 {
		common.need, common.common = len(common.list), true
		return common
	}
	// One shared word is a coincidence in a longer prompt.
	topic.need = 1
	if len(topic.list) > 2 {
		topic.need = 2
	}
	return topic
}

// match quotes every form so user input cannot inject FTS5 syntax. It may
// admit unrelated longer words, which hits rejects.
func (t searchTerms) match() string {
	var forms []string
	for _, term := range t.list {
		forms = append(forms, `"`+term.word+`"`)
		if len(term.stems) > 1 {
			continue
		}
		if base := term.stems[0]; len(base) > 3 {
			forms = append(forms, `"`+base+`" *`)
		} else {
			for _, ending := range append(wordEndings, "") {
				forms = append(forms, `"`+base+ending+`"`)
			}
		}
	}
	return strings.Join(forms, " OR ")
}

func wordBreak(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }

// hits counts the terms in the title and in both texts together.
func (t searchTerms) hits(title, text string) (inTitle, total int) {
	var found [maxTerms]int
	count := func(text string) (n int) {
		for word := range strings.FieldsFuncSeq(foldText(text), wordBreak) {
			base := ""
			for i, term := range t.list {
				for j, part := range term.stems {
					if found[i]&(1<<j) != 0 || part[0] != word[0] {
						continue
					}
					if base == "" {
						base = stem(word)
					}
					if sameStem(part, base) {
						found[i] |= 1 << j
					}
				}
			}
		}
		for i, term := range t.list {
			if found[i] == 1<<len(term.stems)-1 {
				n++
			}
		}
		return n
	}
	inTitle = count(title)
	return inTitle, count(text)
}
