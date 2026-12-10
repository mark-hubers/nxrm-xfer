package secret

import "testing"

// IsReference decides whether a bare NEXUS_PASSWORD from the environment may be
// applied to a user reference, so every shape Resolve DISPATCHES on has to be
// recognised here too.
//
// The failure this pins is drift, not logic. Resolve refuses a password handed
// in alongside a reference. So the day a third reference shape is added to
// Resolve's switch and not to IsReference, the command layer starts injecting
// the environment's password into it, and a working credential becomes a hard
// error - on the machines most likely to have NEXUS_PASSWORD exported for
// something else, which is to say the ones already using the tool.
//
// This cannot be an end-to-end test. Driving the real binary with an op://
// reference reaches the real op CLI: written once, it hung for thirty seconds
// on a 1Password prompt and put a dialog on Mark's screen, outside the five
// degrees of vision he has. The prefix list is the part that drifts, and it is
// checkable here without a vault.
func TestIsReferenceKnowsEveryShapeResolveDispatchesOn(t *testing.T) {
	references := []string{
		"op://VAULT/item/field",
		"op://Nexus/nexus-readonly/password",
		// Account numbers stay redacted here, as they are everywhere else in
		// this repo. IsReference matches on the prefix and never reads them,
		// so a real one would buy the test nothing and put an identifier in a
		// company repo that the docs deliberately write as ACCOUNT.
		"arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/nexus-readonly",
		"arn:aws:secretsmanager:us-west-2:ACCOUNT:secret:whatever",
	}
	for _, ref := range references {
		if !IsReference(ref) {
			t.Errorf("IsReference(%q) = false, so the command layer would hand it "+
				"NEXUS_PASSWORD and Resolve would refuse the pair", ref)
		}
	}

	// Plain accounts MUST be false, or the fix this guards stops working: the
	// environment password would never reach the account that needs it.
	accounts := []string{
		"upload-team-allrepo",
		"nexus-readonly",
		"flag-user",
		"",
	}
	for _, acct := range accounts {
		if IsReference(acct) {
			t.Errorf("IsReference(%q) = true, so a plain account would never pick up "+
				"NEXUS_PASSWORD", acct)
		}
	}
}
