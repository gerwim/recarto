package memory

import (
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
)

func TestMissingDetail(t *testing.T) {
	e := &Engine{floor: true, emb: embedding.Default()}
	for _, tc := range []struct {
		question, note string
		missing        bool
	}{
		{"How long does the lock last?", "The editor takes an exclusive lock.", true},
		{"How long does the lock last?", "Keep it until checkout closes.", false},
		{"How often is the snapshot refreshed?", "Refresh on each successful deployment.", false},
		{"How long are reports kept?", "Keep reports for half a year.", false},
		{"How many replicas should we run?", "Run three replicas.", false},
		{"How many replicas should we run?", "Run a single replica per region.", false},
		{"How much storage does one preview need?", "Previews are created on demand.", true},
		{"How much storage does one preview need?", "Previews use half the space of the original.", false},
		{"How much does shipping cost?", "Shipping varies with parcel weight.", false},
		{"How many replicas should we run?", "Replicas are replaced when the deployment fails.", true},
		{"What should the importer do with a discount?", "Reject excessive discounts.", false},
		{"What is the port for the proxy?", "Listen on localhost:3128.", false},
		{"Which format does the backup use?", "Write JSON lines.", false},
		{"What colour is the indicator?", "Blue means idle.", false},
		{"Which permissions do we grant?", "Grant permission to view reports.", false},
		{"Which printer does the courier use?", "Pickup labels carry the parcel weight.", true},
		{"What colour is the indicator?", "☁️", false},
		{"What is the field?", "", false},
		{"Which indentation setting does the XML writer use?", "The XML writer calls the built-in encoder.", true},
		{"Which format does the CSV importer emit?", "The CSV importer writes JSON.", false},
		{"What port does the HTTP/2 service use?", "The HTTP/2 service uses 2222.", false},
		{"Which format does the `CSV` importer emit?", "The importer emits `parquet`.", false},
		{"How do I change the priority of a build job?", "The scheduler starts a build job on any available machine.", true},
		{"How do I change the priority of a build job?", "Set build job priority in the scheduler.", false},
		{"Can a reader annotate a chapter after it has been published?", "A reader can annotate a chapter with a comment.", true},
		{"Can a reader annotate a chapter after it has been published?", "Once published, chapters only accept annotations by a paid reader.", false},
		{"Does the server send reports to a staging directory?", "The server stores reports in the database.", true},
		{"Does the server send reports to a staging directory?", "The server first writes reports to the staging directory.", false},
		{"Can a customer add a tax receipt when paying an invoice?", "A customer can pay an invoice by card.", true},
		{"Which format does a book export use?", "Book export writes PDF.", false},
		{"What is the connection timeout for the API client?", "The API client uses the default transport.New function.", true},
		{"What is the connection timeout for the API client?", "The default is 60s.", false},
		{"What is the deadline for a new application?", "Submit a new application by Friday at noon.", false},
		{"What is the timeout for an API call?", "Use API_CALL_DEADLINE.", false},
		{"What sets the number of photo previews?", "Previews are created on demand.", true},
		{"What sets the number of photo previews?", "The number of previews depends on the album.", false},
		{"Which time zone should I use for the weekly meeting?", "Schedule each meeting in local time at the venue.", false},
		{"Where is the first error if the output disappeared from the build log?", "Keep just the tail of the failed build log. Store the complete output separately.", false},
		{"Why is the entry different from the plain filename field?", "Use the encoded entry in preference to the plain filename parameter.", false},
	} {
		if got := e.MissingDetail(tc.question, tc.note); got != tc.missing {
			t.Errorf("MissingDetail(%q, %q) = %t, want %t", tc.question, tc.note, got, tc.missing)
		}
	}
	e.emb = nil
	if e.MissingDetail("Which printer does the courier use?", "Pickup labels carry the parcel weight.") {
		t.Error("field comparison must leave keyword-only results alone")
	}
	e.floor = false
	if e.MissingDetail("How many replicas should we run?", "Use replicas in production.") {
		t.Error("disabled relevance floor suppressed a note")
	}
}
