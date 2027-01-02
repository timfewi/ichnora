package core

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxTerms = 32

// wordRE finds words and identifiers. Marks and underscores alone, such as the
// variation selector of an emoji, are not indexed. Characters that Unicode has
// not assigned are.
var wordRE = regexp.MustCompile(`[\p{L}\p{M}\p{N}\p{Co}\p{Cn}_]*[\p{L}\p{N}\p{Co}\p{Cn}][\p{L}\p{M}\p{N}\p{Co}\p{Cn}_]*`)

// commonWords name no topic. They neither select claims nor count as a match.
// The last English line holds the pieces of contractions such as "don't". Words
// that are just as likely to name a tool or method, such as "bin", "man" and
// "get", stay searchable.
var commonWords = wordSet(`a about after again all also am an and any anything are as at be been before but by can
	could did do does everything explain for from give had has have he her here him his how i if in into is it
	its just know let many may me more most my need new no not now of ok okay on one only or our out please she
	should show so some something such tell than thank thanks that the their them then there these they thing things
	think this those to too us use using very want was we were what when where which while who why will with would
	yes you your
	aren couldn d didn doesn don hadn hasn haven isn ll m re s shouldn t ve wasn weren won wouldn
	aber alle als am auch auf aus bei bis bitte da danke dann das dass dein dem den denn der des die diese dieser
	dieses doch du ein eine einem einen einer eines er es fur gibt haben hat hier ich ihr im ist ja jetzt kann
	kannst kein keine konnen mach machen mal mehr mein mir mit muss nach nein nicht noch nochmal nun nur ob oder
	ohne schon sein sich sie sind soll uber um und uns vom von vor war warum weil weiter welche welchem welchen
	welcher welches wenn wer werden wie wieder wir wird wo zu zum zur`)

func wordSet(text string) map[string]bool {
	set := make(map[string]bool)
	for _, word := range strings.Fields(text) {
		set[word] = true
	}
	return set
}

// baseLetter mirrors the FTS5 tokenizer, which removes Latin diacritics and
// joins letter variants, see TestFoldingMatchesIndex.
var baseLetter = func() map[rune]rune {
	base := make(map[rune]rune)
	for _, group := range strings.Fields(`aàáâãäåāăąǎǟǻȁȃȧḁạảấầẩẫậắằẳẵặ bḃḅḇ
		cçćĉċčḉ dďḋḍḏḑḓ eèéêëēĕėęěȅȇȩḕḗḙḛḝẹẻẽếềểễệ fḟ gĝğġģǧǵḡ hĥȟḣḥḧḩḫẖ
		iìíîïĩīĭįǐȉȋḭḯỉị jĵǰ kķǩḱḳḵ lĺļľḷḹḻḽ mḿṁṃ nñńņňǹṅṇṉṋ
		oòóôõöōŏőơǒǫǭȍȏȫȭȯȱṍṏṑṓọỏốồổỗộớờởỡợ pṕṗ rŕŗřȑȓṙṛṝṟ sśŝşšſșṡṣṥṧṩẛſ
		tţťțṫṭṯṱẗ uùúûüũūŭůűųưǔǖǘǚǜȕȗṳṵṷṹṻụủứừửữự vṽṿ wŵẁẃẅẇẉẘ xẋẍ
		yýÿŷȳẏẙỳỵỷỹ zźżžẑẓẕ
		βϐ εϵ θϑ ιι κϰ μµ πϖ ρϱ σς φϕ`) {
		letters := []rune(group)
		for _, letter := range letters[1:] {
			base[letter] = letters[0]
		}
	}
	return base
}()

// diacritics are the only marks that the tokenizer removes. It separates words
// at any other mark.
var diacritics = &unicode.RangeTable{R16: []unicode.Range16{
	{0x300, 0x304, 1}, {0x306, 0x30c, 1}, {0x30f, 0x311, 2}, {0x31b, 0x31b, 1},
	{0x323, 0x328, 1}, {0x32d, 0x32e, 1}, {0x330, 0x331, 1},
}}

func foldText(text string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf {
			return r
		}
		if unicode.Is(diacritics, r) {
			return -1
		}
		if base, found := baseLetter[r]; found {
			return base
		}
		return r
	}, strings.ToLower(text))
}

// minStem keeps short words such as "bed" whole.
const minStem = 3

var wordEndings = []string{"ing", "ed", "es", "er", "en", "e", "s"}

// stem removes inflections that English and German share closely enough to
// compare a question with a statement. Both sides use the same rule.
func stem(word string) string {
	for {
		base := word
		for _, ending := range wordEndings {
			if cut, found := strings.CutSuffix(word, ending); found && len(cut) >= minStem && !strings.HasSuffix(word, "ss") {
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

// A stem of at least prefixStem bytes also matches a derived form that is up to
// maxSuffix bytes longer, such as a noun. A number is never such an ending.
const prefixStem, maxSuffix = 5, 5

func sameStem(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return a == b || len(a) >= prefixStem && len(b)-len(a) <= maxSuffix && strings.HasPrefix(b, a) &&
		!strings.ContainsFunc(b[len(a):], unicode.IsNumber)
}

// searchTerm is one query word. An ordinary word has its stem as the only
// part. The parts of an identifier with underscores, or of a word that the
// tokenizer splits at a mark, must appear in sequence.
type searchTerm struct {
	word  string
	parts []string
	// literal is set for an identifier such as "to_be". Its parts are common
	// words, so a claim must contain the same identifier as a whole.
	literal string
}

func identifier(word string) bool {
	return strings.Contains(word, "_") || objectiveIdentifier.MatchString(word)
}

// A specific path in a question gives a single generic word less weight.
func queryPath(query string) string {
	var path string
	for word := range strings.FieldsSeq(query) {
		word = strings.TrimSuffix(strings.Trim(word, "[](){}<>`'\",:;!?"), ".")
		if !strings.Contains(word, "/") {
			continue
		}
		if path != "" || !filepath.IsLocal(word) || strings.Contains(word, ":") || filepath.Ext(word) == "" {
			return ""
		}
		path = filepath.Clean(word)
	}
	return path
}

// key is the same for spellings that find the same claims.
func (t searchTerm) key() string { return cmp.Or(t.literal, strings.Join(t.parts, "_")) }

type searchTerms struct {
	list []searchTerm
	need int
	// words holds the accepted spellings, also of repeated terms.
	words map[string]bool
	// common reports a common word, which is left out of the list.
	common        bool
	path          string
	hasIdentifier bool
}

type matchLevel int

const (
	matchFull  matchLevel = iota // enough of the query
	matchTitle                   // too few terms, but one names the claim
	matchWord                    // a coincidence in the text
)

func (t searchTerms) level(hits, titleHits int) matchLevel {
	switch {
	case hits >= t.need:
		return matchFull
	case titleHits > 0:
		return matchTitle
	}
	return matchWord
}

// weakMatch marks a claim that shares a single word with the query, outside its title.
func weakMatch(hits, titleHits int) bool { return hits == 1 && titleHits == 0 }

// hiddenWord stands for a hidden ID in a text. Like the ID in the index, it
// joins an adjacent word. Unicode reserves the character for internal use, and
// no query word contains it.
var hiddenWord = strings.Repeat("\U0010FFFF", 4)

func queryWords(query string) []string {
	return wordRE.FindAllString(strings.NewReplacer(hiddenClaim, " ", "\U0010FFFF", " ").Replace(query), -1)
}

// wordParts returns nothing for a word that cannot be searched.
func wordParts(word string) []string {
	if utf8.RuneCountInString(word) > 64 {
		return nil
	}
	return strings.FieldsFunc(foldText(word), wordBreak)
}

// commonWord reports a plain common word. An identifier such as "__new__" is
// none, although its only part is.
func commonWord(word string, parts []string) bool {
	return len(parts) == 1 && commonWords[parts[0]] && !strings.Contains(word, "_")
}

func parseTerms(query string) searchTerms {
	t := searchTerms{words: make(map[string]bool)}
	if strings.Contains(query, "/") {
		t.path = queryPath(query)
	}
	seen := make(map[string]bool)
	for _, word := range queryWords(query) {
		if len(t.list) == maxTerms {
			break
		}
		parts := wordParts(word)
		if len(parts) == 0 {
			continue
		}
		if commonWord(word, parts) {
			t.common = true
			continue
		}
		t.words[word] = true
		t.hasIdentifier = t.hasIdentifier || identifier(word)
		term := searchTerm{word: word, parts: parts}
		if !slices.ContainsFunc(parts, func(part string) bool { return !commonWords[part] }) {
			term.literal = foldText(word)
		} else if len(parts) == 1 {
			parts[0] = stem(parts[0])
		}
		if key := term.key(); !seen[key] {
			seen[key] = true
			t.list = append(t.list, term)
		}
	}
	// One shared word is a coincidence in a longer prompt.
	t.need = 1
	if len(t.list) > 2 {
		t.need = 2
	}
	return t
}

// QueryToken describes a distinct lexical term before project lookup.
type QueryToken struct {
	Word       string `json:"word"`
	Key        string `json:"key"`
	Identifier bool   `json:"identifier,omitempty"`
}

// Tokenize uses the retrieval parser offline. Without a project grant all
// embedded claim IDs are hidden, including during objective selection.
func Tokenize(text string, objective bool) []QueryToken {
	text = hideSpans(text, claimSpans(text))
	if objective {
		text, _ = objectiveQuery(text)
	}
	terms := parseTerms(text)
	out := make([]QueryToken, len(terms.list))
	for i, t := range terms.list {
		out[i] = QueryToken{Word: t.word, Key: t.key(), Identifier: identifier(t.word)}
	}
	return out
}

// match quotes every form so user input cannot inject FTS5 syntax. It admits
// every claim that hits can count and unrelated longer words, which hits rejects.
func (t searchTerms) match() string {
	forms := make([]string, len(t.list))
	for i, term := range t.list {
		forms[i] = `"` + term.word + `"`
		base := term.parts[0]
		if len(term.parts) > 1 || term.literal != "" || len(base) < minStem {
			continue
		}
		base = base[:min(len(base), max(prefixStem, len(base)-maxSuffix))]
		prefix := `"` + strings.ToValidUTF8(base, "") + `" *`
		if len(term.word) == utf8.RuneCountInString(term.word) {
			forms[i] = prefix
		} else {
			// The tokenizer cannot lower the letters of newer alphabets.
			forms[i] += " OR " + prefix
		}
	}
	return strings.Join(forms, " OR ")
}

// wordBreak separates words like the FTS5 tokenizer, which keeps private-use
// and unassigned characters.
func wordBreak(r rune) bool { return !unicode.In(r, unicode.L, unicode.N, unicode.Co, unicode.Cn) }

// hits counts the matched terms in the title and in all texts together. It
// returns no more than the number of distinct words that matched, so a single
// word never answers two terms. For the limit of two terms in need, this is
// exact in any order of words. Higher counts only rank and may be too high. An identifier in the query matches as a whole
// within one text, the longest first. If a query names identifiers that overlap,
// this can count too few terms but never too many. Separate query words also
// match the parts of an identifier.
func (t searchTerms) hits(title string, texts ...string) (inTitle, total int) {
	inTitle, total, _, _ = t.countHits(title, texts...)
	return inTitle, total
}

// A single matching identifier can be precise even in the body. A number
// alone in a longer question offers little evidence of a shared topic.
func (t searchTerms) countHits(title string, texts ...string) (inTitle, total int, first string, named bool) {
	if len(t.list) == 0 {
		return 0, 0, "", false
	}
	var found [maxTerms]bool
	// An identifier is one match but uses all its words.
	terms, matched, used := 0, make(map[string]bool), make(map[string]bool)
	hit := func(i int, match string, words ...string) {
		if terms == 0 {
			first = t.list[i].word
		}
		if !found[i] {
			found[i] = true
			named = named || (t.hasIdentifier && identifier(t.list[i].word))
			terms++
		}
		matched[match] = true
		for _, word := range words {
			if !commonWords[word] {
				used[word] = true
			}
		}
	}
	scan := func(words []string) {
		for len(words) > 0 {
			size, longest, base := 1, 0, ""
			for i, term := range t.list {
				if n := len(term.parts); n > size && n <= len(words) && term.literal == "" && slices.Equal(words[:n], term.parts) {
					size, longest = n, i
				}
			}
			if size > 1 {
				hit(longest, t.list[longest].word, words[:size]...)
			}
			for i, term := range t.list {
				if size > 1 || len(term.parts) > 1 || term.literal != "" || term.parts[0][0] != words[0][0] || commonWords[words[0]] {
					continue
				}
				if base == "" {
					base = stem(words[0])
				}
				if sameStem(term.parts[0], base) {
					hit(i, base, words[0])
				}
			}
			words = words[size:]
		}
	}
	count := func(text string) int {
		text = foldText(strings.ReplaceAll(text, hiddenClaim, hiddenWord))
		for i, term := range t.list {
			if term.literal == "" {
				continue
			}
			// The words of a match answer no other term.
			text = wordRE.ReplaceAllStringFunc(text, func(word string) string {
				if word != term.literal {
					return word
				}
				hit(i, word, word)
				return hiddenWord
			})
		}
		scan(strings.FieldsFunc(text, wordBreak))
		return min(terms, len(matched), len(used))
	}
	inTitle = count(title)
	total = inTitle
	for _, text := range texts {
		if total == len(t.list) {
			break
		}
		if text != "" {
			total = count(text)
		}
	}
	return inTitle, total, first, named
}
