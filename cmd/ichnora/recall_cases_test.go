package main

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
