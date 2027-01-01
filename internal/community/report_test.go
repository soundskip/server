package community

import (
	"context"
	"strings"
	"testing"
)

func TestReportDismissalCannotBeResetByUntrustedReporter(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	credential, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := s.Authenticate(ctx, credential.Credential)
	if err != nil {
		t.Fatal(err)
	}
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	_, trustedReporter := invited(t, s, true)
	_, untrustedReporter := invited(t, s, false)
	key := strings.Repeat("c", 64)
	id := submitTest(t, s, a, "a", publicationFixture(key))
	submitTest(t, s, b, "b", publicationFixture(key))
	drain(t, s)
	if err := s.Report(ctx, trustedReporter, id, "incorrect"); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
	if err := s.Moderate(ctx, admin, id, "dismiss-reports", "rechecked synthetic observation"); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 1)
	if err := s.Report(ctx, untrustedReporter, id, "abuse"); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 1)
	if err := s.Report(ctx, trustedReporter, id, "incorrect"); err != nil {
		t.Fatal(err)
	}
	if len(drain(t, s)) != 0 {
		t.Fatal("duplicate report reset review")
	}
	if err := s.Grant(ctx, untrustedReporter.ID, true, false); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
}
