package charge_test

import (
	"testing"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
)

func TestAttribute(t *testing.T) {
	cases := []struct {
		audit, claimed, fallback string
		subject                  string
		source                   charge.Source
	}{
		{"user:ana", "user:bo", "user:lab", "user:ana", charge.SourceAudit},
		{"sink:queue", "user:bo", "user:lab", "user:bo", charge.SourceExtension},
		{"", "user:bo", "user:lab", "user:bo", charge.SourceExtension},
		{"sink:queue", "", "user:lab", "sink:queue", charge.SourceAudit},
		{"", "", "user:lab", "user:lab", charge.SourcePrinterDefault},
		{"", "", "", "", charge.SourceNone},
	}

	for _, c := range cases {
		subject, source := charge.Attribute(c.audit, c.claimed, c.fallback)
		if subject != c.subject || source != c.source {
			t.Errorf("Attribute(%q, %q, %q) = %q, %s; want %q, %s",
				c.audit, c.claimed, c.fallback, subject, source, c.subject, c.source)
		}
	}

	if charge.IsPerson("sink:queue") || charge.IsPerson("user:") || !charge.IsPerson("user:ana") {
		t.Error("IsPerson misjudged a subject")
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		policy   charge.Policy
		finished bool
		target   charge.Target
		review   charge.Review
	}{
		{charge.PolicyChargeUser, true, charge.TargetUser, charge.ReviewNone},
		{charge.PolicyOverhead, true, charge.TargetUser, charge.ReviewNone},
		{charge.PolicyReview, true, charge.TargetUser, charge.ReviewNone},
		{charge.PolicyChargeUser, false, charge.TargetUser, charge.ReviewNone},
		{charge.PolicyOverhead, false, charge.TargetOverhead, charge.ReviewNone},
		{charge.PolicyReview, false, charge.TargetUser, charge.ReviewPending},
		{charge.Policy("typo"), false, charge.TargetUser, charge.ReviewNone},
	}

	for _, c := range cases {
		target, review := charge.Decide(c.policy, c.finished)
		if target != c.target || review != c.review {
			t.Errorf("Decide(%s, %v) = %s, %s; want %s, %s", c.policy, c.finished, target, review, c.target, c.review)
		}
	}
}

func TestPolicyValid(t *testing.T) {
	if !charge.PolicyReview.Valid() || charge.Policy("").Valid() {
		t.Fatal("Valid misjudged a policy")
	}
}
