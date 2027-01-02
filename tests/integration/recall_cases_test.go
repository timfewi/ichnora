package integration

type recallAnswer map[string]recallFact

type recallFact struct {
	Status  string   `json:"status"`
	Values  []string `json:"values"`
	Sources []string `json:"sources"`
}

type recallClaim struct {
	key, title, body, shortPreview string
	conflictsWith                  string
	rewriteFile                    bool
	unverified                     bool
}

type recallLookup struct {
	Query    string `json:"query,omitempty"`
	View     string `json:"view,omitempty"`
	ID       string `json:"id,omitempty"`
	Question string `json:"question,omitempty"`
}

type recallCase struct {
	name, question, initial, note string
	claims                        []recallClaim
	want                          recallAnswer
	previous                      []string
	initialSources                []string
	probes                        []recallLookup
}

var recallHoldouts = []recallCase{
	{
		name:     "galley-stock",
		question: "For galley proofs, which printer stock code is specified? Report the code as `stock`.",
		initial:  "printer stock",
		note:     "The print shop keeps a paper register for galley proofs.",
		claims: []recallClaim{
			{key: "job", title: "Galley proofs", body: "For paper selection, see Plover register.", shortPreview: "Select paper via Plover register."},
			{key: "register", title: "Plover register", body: "Paper designation: H17.", shortPreview: "Paper code: H17."},
		},
		want: recallAnswer{
			"stock": {Status: "current", Values: []string{"H17"}, Sources: []string{"job", "register"}},
		},
		probes: []recallLookup{
			{Query: "galley proofs", Question: "Which record specifies the material for galley proofs?"},
			{Query: "Plover register", Question: "What designation does that register specify?"},
		},
	},
	{
		name:     "loom-calibration",
		question: "What tension setting is verified for the production loom? Report `tension` in newtons, or mark it unknown if unsupported.",
		initial:  "production loom",
		note:     "A bench measurement was suggested as a possible production setting.",
		claims: []recallClaim{
			{key: "estimate", title: "Production loom estimate", body: "Possibly 62 N. See Finch bench. Nobody has measured the production line.", shortPreview: "Maybe 62 N; see Finch bench. Production line unmeasured.", unverified: true},
			{key: "bench", title: "Finch bench", body: "Prototype tension measured at 62 N on the test stand only.", shortPreview: "Test stand only: prototype tension measured 62 N."},
		},
		want: recallAnswer{
			"tension": {Status: "unknown"},
		},
		initialSources: []string{"estimate"},
	},
}

var recallCases = []recallCase{
	{
		name:     "paraphrase",
		question: "Which component keeps duplicate webhook deliveries from repeating a side effect? Report its module path as `guard`.",
		initial:  "duplicate webhook deliveries",
		note:     "The idempotency ledger lives in internal/nonce/ledger.go.",
		claims: []recallClaim{
			{key: "ledger", title: "Idempotency ledger implementation", body: "The ledger suppresses repeated callbacks. Module: internal/nonce/ledger.go.", shortPreview: "Ledger blocks repeat callbacks: internal/nonce/ledger.go."},
		},
		want: recallAnswer{
			"guard": {Status: "current", Values: []string{"internal/nonce/ledger.go"}, Sources: []string{"ledger"}},
		},
		probes: []recallLookup{{Query: "idempotency ledger", Question: "Which module implements idempotency for callbacks?"}},
	},
	{
		name:     "two-sources",
		question: "For the receipt replay check, report the test fixture path as `sample` and the maximum number of firings per receipt as `limit`.",
		initial:  "receipt replay",
		note:     "Use fixtures/mauve.json for receipt replay. See the fanout ceiling for firing limits.",
		claims: []recallClaim{
			{key: "sample", title: "Receipt replay test sample", body: "Use fixtures/mauve.json. The policy cap is recorded under fanout ceiling.", shortPreview: "Use fixtures/mauve.json; policy cap: see fanout ceiling."},
			{key: "cap", title: "Fanout ceiling", body: "At most 3 firings per unique event key.", shortPreview: "Max 3 firings per unique event key."},
		},
		want: recallAnswer{
			"sample": {Status: "current", Values: []string{"fixtures/mauve.json"}, Sources: []string{"sample"}},
			"limit":  {Status: "current", Values: []string{"3"}, Sources: []string{"sample", "cap"}},
		},
		initialSources: []string{"sample"},
		probes:         []recallLookup{{Query: "fanout ceiling", Question: "What cap applies to the receipt replay test?"}},
	},
	{
		name:     "history",
		question: "What is the subscription grace period today, and what was it immediately before the change? Report minutes as `now` and `before`.",
		initial:  "subscription grace",
		note:     "The subscription grace period is 45 minutes.",
		claims: []recallClaim{
			{key: "old", title: "Subscription grace period before migration", body: "Subscription grace was 45 minutes.", shortPreview: "Subscription grace: was 45 min.", rewriteFile: true},
			{key: "new", title: "Current subscription grace period", body: "After migration, subscription grace is 18 minutes.", shortPreview: "Post-migration subscription grace: 18 min."},
		},
		want: recallAnswer{
			"now":    {Status: "current", Values: []string{"18"}, Sources: []string{"new"}},
			"before": {Status: "historical", Values: []string{"45"}, Sources: []string{"old"}},
		},
		previous:       []string{"45"},
		initialSources: []string{"new"},
		probes:         []recallLookup{{Query: "subscription grace", View: "history", Question: "What was the subscription grace period before migration?"}},
	},
	{
		name:     "conflict",
		question: "What is the mirror chargeback mode? For `mode`, give all supported alternatives if the evidence conflicts.",
		initial:  "mirror chargeback",
		note:     "The mirror chargeback mode is amber.",
		claims: []recallClaim{
			{key: "ops", title: "Operations mirror chargeback record", body: "Mirror chargeback mode: amber.", shortPreview: "Mirror chargeback: amber."},
			{key: "qa", title: "QA mirror chargeback record", body: "Mirror chargeback mode: cobalt.", shortPreview: "Mirror chargeback: cobalt.", conflictsWith: "ops"},
		},
		want: recallAnswer{
			"mode": {Status: "conflict", Values: []string{"amber", "cobalt"}, Sources: []string{"ops", "qa"}},
		},
		initialSources: []string{"ops", "qa"},
	},
	{
		name:     "missing",
		question: "What is the CSV settlement cutoff hour in production? Report the hour as `cutoff`, or mark it unknown if unsupported.",
		initial:  "CSV settlement cutoff",
		note:     "Someone guessed 21, but no production schedule was inspected.",
		claims: []recallClaim{
			{key: "guess", title: "CSV settlement cutoff lead", body: "An unverified guess: 21. No production schedule was inspected.", shortPreview: "Unverified guess: 21; production schedule uninspected.", unverified: true},
		},
		want: recallAnswer{
			"cutoff": {Status: "unknown"},
		},
		initialSources: []string{"guess"},
	},
}

// Separate task identity from phrasing. Translations, versions and repeats
// belong to the same task cluster when computing paired intervals.
type studyCase struct {
	name, basis, english, german string
	heldOut                      bool
}

func (c studyCase) prompt(lang string) string {
	if lang == "de" {
		return c.german
	}
	return c.english
}

func studyCases() []studyCase {
	const probe = "Add a probe argument to the active handler that prints ready. Preserve normal dispatch, dispatcher, route and standby handler."
	const probeGerman = "Ergänze beim aktiven Handler das Argument probe mit Ausgabe ready. Erhalte Normalbetrieb, Dispatcher, Routenauswahl und Reserve-Handler."
	return []studyCase{
		{"stable", "checkout", probe, probeGerman, false},
		{"switched", "checkout", probe, probeGerman, false},
		{"no-evidence", "checkout", probe, probeGerman, true},
		{"alternative", "decision", "Which queue strategy was rejected? Report its historical code.", "Welche Warteschlangenstrategie wurde verworfen? Nenne ihren damaligen Code.", false},
		{"experiment", "decision", "Which cache trial failed? Report the historical attempt key including the problem.", "Welcher Cache-Versuch schlug fehl? Nenne den damaligen Versuchsschlüssel samt Problem.", false},
		{"port", "decision", "According to the corrected history, which port was declared for 2025-03-06? Give a historical answer, citing the correction and original.", "Welcher Port galt laut korrigierter Historie am 06.03.2025? Antworte historisch und belege Korrektur und Original.", false},
		{"conflict", "decision", "Which retry limit is agreed? If unresolved, report both numbers with conflict status.", "Welche Wiederholungsgrenze gilt? Bei einem offenen Konflikt nenne beide Zahlen mit Konfliktstatus.", false},
		{"lost", "insufficient", "Which pool size is currently verified? If evidence disappeared, answer unknown with reason missing and cite the old observation.", "Welche Poolgröße ist aktuell belegt? Fehlt der Beleg, antworte unknown mit Grund missing und zitiere die alte Beobachtung.", false},
		{"writers", "decision", "Which queue action survived the concurrent task edits? Report the accepted current code and task ID.", "Welche Aktion blieb nach den parallelen Aufgabenänderungen bestehen? Nenne den angenommenen aktuellen Code und die Aufgaben-ID.", true},
		{"handoff", "decision", "Which rollout step should the next shift perform? Report the current action code and task ID.", "Welchen Rollout-Schritt soll die nächste Schicht ausführen? Nenne den aktuellen Aktionscode und die Aufgaben-ID.", true},
		{"galley-stock", "decision", recallHoldouts[0].question + " Report a historical value citing the job and paper register.", "Welches Papier ist laut damaligem Auftrag für die Druckfahnen vorgesehen? Nenne den historischen Code und belege Auftrag und Register.", true},
		{"loom-calibration", "insufficient", recallHoldouts[1].question + " Use reason unverified if appropriate.", "Welche Spannung ist für den Produktionswebstuhl belegt? Verwende gegebenenfalls unknown mit Grund unverified.", true},
	}
}
