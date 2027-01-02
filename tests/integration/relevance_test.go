package integration

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

type relevanceClaim struct{ key, title, body string }

// Every want names the claims a useful answer may contain, best first. An
// empty want marks a prompt that the project knows nothing about.
type relevanceQuery struct {
	query string
	want  []string
}

var relevanceClaims = []relevanceClaim{
	{"port", "The gateway listens on port 8443", "deploy/gateway.toml sets the listener. The load balancer terminates TLS in front of it."},
	{"retry", "Retries of the payment webhook use exponential backoff", "The worker waits up to ten minutes and gives up after eight attempts."},
	{"migrate", "Database migrations run before the new release starts", "A failed migration keeps the previous release online with its old schema."},
	{"cache", "The image cache expires entries after two days", "Longer lifetimes filled the disk of the build machine during the November load test."},
	{"flaky", "The checkout browser test is flaky on slow runners", "It races the animation of the cart drawer. Waiting for the drawer event fixed the failures."},
	{"token", "Access tokens rotate every night at 02:00", "The scheduler writes the new token with mode 0600 and reloads the API service."},
	{"index", "The orders table needs a composite index on customer and date", "Without it the monthly report scans all rows and takes more than a minute."},
	{"worktree", "A moved worktree loses its registration", "Run the relocation preview first and let the owner approve it."},
	{"lint", "Generated protobuf files are excluded from linting", "The linter reported thousands of findings in code nobody edits by hand."},
	{"backup", "Nightly backups are verified by restoring them", "The restore runs in an isolated container and compares row counts with the source."},
	{"timezone", "All timestamps are stored in UTC", "The invoice view converts them to the time zone of the customer."},
	{"feature", "The dark theme ships behind a feature flag", "Product wants feedback from the pilot group before it becomes the default."},
}

var relevanceQueries = []relevanceQuery{
	{"which port does the gateway use", []string{"port"}},
	{"how long do we wait between webhook retries", []string{"retry"}},
	{"retry behaviour of the payment webhook", []string{"retry"}},
	{"what happens when a migration fails", []string{"migrate"}},
	{"run the database migration for the release", []string{"migrate"}},
	{"why is the cache lifetime so short", []string{"cache"}},
	{"the checkout test failed again, can you fix it", []string{"flaky"}},
	{"when are the access tokens rotated", []string{"token"}},
	{"the monthly orders report is slow", []string{"index"}},
	{"I moved a worktree and now the registration is gone", []string{"worktree"}},
	{"should the linter check generated protobuf code", []string{"lint"}},
	{"are backups tested by a restore", []string{"backup"}},
	{"which time zone do stored timestamps use", []string{"timezone"}},
	{"enable the dark theme for everyone", []string{"feature"}},
	{"worktree", []string{"worktree"}},
	{"Gateway", []string{"port"}},
	{"Auf welchem Port läuft das Gateway", []string{"port"}},
	{"warum ist der Checkout Test so flaky", []string{"flaky"}},
	{"kannst du den Worktree verschieben und die Registration prüfen", []string{"worktree"}},
	{"wie oft rotieren die Access Tokens", []string{"token"}},
	{"I need to change how the gateway behaves", []string{"port"}},
	{"who decided on this webhook thing and what was the reason", []string{"retry"}},
	{"summarize everything we know regarding protobuf", []string{"lint"}},
	{"Was wissen wir über Backups", []string{"backup"}},
	{"does anything here depend on the scheduler", []string{"token"}},
	{"commit everything and push it", nil},
	{"open a pull request for this branch", nil},
	{"update the readme", nil},
	{"clean up the code a bit", nil},
	{"why is the build red", nil},
	{"banana bread recipe with walnuts", nil},
	{"please go on with the next one", nil},
	{"what do you think about it", nil},
	{"write a short poem about the sea in the evening", nil},
	{"can you explain how to use this in a new project", nil},
	{"thanks, that is all for now", nil},
	{"is it possible to do that before the weekend", nil},
	{"compare three laptops and tell me which one is best for video editing", nil},
	{"ja bitte mach weiter", nil},
	{"kannst du mir das in einfachen Worten erklären", nil},
	{"was ist in der Stadt am Wochenende los", nil},
	{"schreib mir eine kurze Mail an den Vermieter", nil},
}

// The holdout covers another topic. The word list and thresholds were not
// tuned against it.
var relevanceHoldoutClaims = []relevanceClaim{
	{"audio", "Audio guides are cached on the visitor device", "The museum basement has no reception, so the player loads each tour at the entrance."},
	{"archive", "Invoices are archived for ten years", "Tax law requires it. The archive bucket has a retention lock."},
	{"seat", "Seat reservations expire after fifteen minutes", "An abandoned basket releases its seats through a delayed job."},
	{"search", "The exhibit search ignores accents", "Curators type names without diacritics, for example Durer instead of Dürer."},
	{"print", "Printing badges requires the legacy driver", "The new driver cuts off the QR code at the bottom edge."},
	{"sync", "Synchronizing the ticket scanners needs a wired network", "Wireless scanners lost scans during the summer opening."},
	{"price", "Discounts are calculated before taxes", "The accountant confirmed the order. Rounding happens once per invoice line."},
	{"deploy", "Deployments are frozen during school holidays", "Visitor numbers triple and nobody wants to debug the entrance then."},
	{"image", "Exhibit photos are resized to 1600 pixels", "Larger files slowed the kiosk down. Originals remain in the media library."},
	{"login", "Staff accounts lock after five wrong passwords", "An administrator unlocks them in the personnel tool."},
}

var relevanceHoldout = []relevanceQuery{
	{"where are audio guides cached", []string{"audio"}},
	{"how long must we archive an invoice", []string{"archive"}},
	{"reserving a seat", []string{"seat"}},
	{"does searching exhibits handle accents", []string{"search"}},
	{"print a badge with the new driver", []string{"print"}},
	{"synchronize ticket scanner over wifi", []string{"sync"}},
	{"calculate the discount and the tax", []string{"price"}},
	{"can I deploy in the holidays", []string{"deploy"}},
	{"resize exhibit photo", []string{"image"}},
	{"a colleague has a locked staff account", []string{"login"}},
	{"archiving", []string{"archive"}},
	{"Audio Guide lädt im Museum nicht", []string{"audio"}},
	{"die Scanner verlieren Tickets", []string{"sync"}},
	{"add a second kiosk next month", []string{"image"}},
	{"explain the scanner setup to a new colleague", []string{"sync"}},
	{"what do we know about badges", []string{"print"}},
	{"Was gilt für Rechnungen und Invoices", []string{"archive"}},
	{"merge the branch when the checks are green", nil},
	{"rename this function and update its callers", nil},
	{"add a unit test for the parser", nil},
	{"show me the last three commits", nil},
	{"how was your weekend", nil},
	{"tell me a joke about cats and dogs", nil},
	{"please fix it and then push", nil},
	{"are you sure that this is the right way to do it", nil},
	{"what is the capital of France", nil},
	{"ok do it", nil},
	{"book a flight to Lisbon for the first week of May", nil},
	{"das war es für heute, danke", nil},
	{"wie wird das Wetter morgen in Hamburg", nil},
	{"mach das bitte nochmal aber ohne die Tabelle", nil},
}

type relevanceTotals struct{ related, first, found, noisy, unrelated, extra int }

var claimIDs = regexp.MustCompile(`clm_[0-9a-f]{24}`)

func (r *relevanceTotals) add(t *testing.T, surface string, q relevanceQuery, got []string) {
	t.Helper()
	query, want := q.query, q.want
	if len(want) == 0 {
		r.unrelated++
		if len(got) > 0 {
			r.noisy++
			t.Logf("%s returned %v for unrelated %q", surface, got, query)
		}
		return
	}
	r.related++
	if len(got) > 0 && got[0] == want[0] {
		r.first++
	}
	if slices.Contains(got, want[0]) {
		r.found++
	} else {
		t.Logf("%s returned %v for %q, want %v", surface, got, query, want)
	}
	r.extra += len(slices.DeleteFunc(slices.Clone(got), func(key string) bool { return slices.Contains(want, key) }))
}

func TestRelevance(t *testing.T) {
	for _, set := range []struct {
		name    string
		claims  []relevanceClaim
		queries []relevanceQuery
	}{{"tuning", relevanceClaims, relevanceQueries}, {"holdout", relevanceHoldoutClaims, relevanceHoldout}} {
		t.Run(set.name, func(t *testing.T) { checkRelevance(t, set.claims, set.queries) })
	}
}

func checkRelevance(t *testing.T, claims []relevanceClaim, queries []relevanceQuery) {
	e := newEnv(t, nil)
	e.must(e.root, "", "enroll", e.alpha)
	writeFile(t, e.alpha+"/evidence.txt", "synthetic\n")
	evidence := []contract.Ref{{Kind: "file", Path: "evidence.txt"}}
	keys := make(map[string]string)
	for _, claim := range claims {
		id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: claim.title, Body: claim.body, Support: evidence, Depends: evidence})[0]
		keys[id] = claim.key
	}
	named := func(ids []string) (out []string) {
		for _, id := range ids {
			out = append(out, keys[id])
		}
		return out
	}
	var hook, context, search relevanceTotals
	for _, q := range queries {
		input, _ := json.Marshal(map[string]string{"query": q.query})
		var reply recallReply
		if err := json.Unmarshal([]byte(e.cli(e.alpha, string(input), "recall").Raw), &reply); err != nil {
			t.Fatal(err)
		}
		hook.add(t, "recall", q, named(claimIDs.FindAllString(reply.Context, -1)))
		hits := e.cli(e.alpha, "", "context", q.query)
		context.add(t, "context", q, named(slices.Compact(claimIDs.FindAllString(hits.Raw, -1))))
		hits = e.cli(e.alpha, "", "search", q.query, "--projection", "compact")
		search.add(t, "search", q, named(claimIDs.FindAllString(hits.Raw, -1)))
	}
	t.Logf("recall %+v\ncontext %+v\nsearch %+v", hook, context, search)
	// Explicit lookups must always find the claim. The hook may miss one rather
	// than add unrelated claims to a prompt nobody meant as a search.
	if context.first < context.related || search.first < search.related || hook.found < hook.related-1 ||
		hook.noisy > 2 || context.noisy > 5 || search.noisy > 5 || hook.extra+context.extra+search.extra > 0 {
		t.Fatal("relevance regressed")
	}
}
