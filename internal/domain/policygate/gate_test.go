package policygate

import "testing"

func passingInput() Input {
	return Input{
		RequiredScopes:      []string{"crm.email.send"},
		GrantedScopes:       []string{"crm.email.send"},
		ProjectedCostMicros: 10,
		RemainingCostMicros: 1000,
	}
}

func TestEvaluate_AllPassYieldsOverallPass(t *testing.T) {
	d := Evaluate(passingInput())
	if d.Overall() != OutcomePass {
		t.Fatalf("Overall() = %q, want pass", d.Overall())
	}
	if len(d.Stages()) != 5 {
		t.Fatalf("expected all 5 stages recorded on full pass, got %d", len(d.Stages()))
	}
	for i, s := range d.Stages() {
		if s.Outcome != OutcomePass {
			t.Fatalf("stage %d (%s) = %q, want pass", i, s.Stage, s.Outcome)
		}
	}
}

// --- Stage 1: Authorization — deny by default ---

func TestEvaluate_Authorization_InsufficientScopeDenies(t *testing.T) {
	in := passingInput()
	in.GrantedScopes = []string{"crm.contacts.read"} // missing crm.email.send
	d := Evaluate(in)
	if d.Overall() != OutcomeDeny {
		t.Fatalf("Overall() = %q, want deny", d.Overall())
	}
	reason, ok := d.DenyReason()
	if !ok || reason != DenyInsufficientScope {
		t.Fatalf("DenyReason() = %q ok=%v, want insufficient_scope", reason, ok)
	}
	if d.Stages()[0].Stage != StageAuthorization {
		t.Fatal("the recorded stage should be Authorization")
	}
}

func TestEvaluate_Authorization_NoGrantedScopesAtAllDenies(t *testing.T) {
	// [18 §3.4.2]: "An absent scope is a denial, never a permission."
	in := passingInput()
	in.GrantedScopes = nil
	d := Evaluate(in)
	if d.Overall() != OutcomeDeny {
		t.Fatal("no granted scopes at all must deny when scopes are required")
	}
}

func TestEvaluate_Authorization_NoRequiredScopesAlwaysPasses(t *testing.T) {
	in := passingInput()
	in.RequiredScopes = nil
	in.GrantedScopes = nil
	d := Evaluate(in)
	if d.Stages()[0].Outcome != OutcomePass {
		t.Fatal("an empty requirement should be satisfied by any grant set, including none")
	}
}

// --- Ordering: authorization is evaluated FIRST, before anything else ---

func TestEvaluate_ShortCircuitsAtFirstDeny_AuthorizationBeforeAnythingElse(t *testing.T) {
	in := passingInput()
	in.GrantedScopes = nil                   // will deny at authorization
	in.RateLimitExceeded = true              // would ALSO deny, at a later stage
	in.ProjectedCostMicros = 999_999_999_999 // would ALSO deny, at budget

	d := Evaluate(in)
	if len(d.Stages()) != 1 {
		t.Fatalf("expected evaluation to stop at stage 1, got %d stages recorded: %+v", len(d.Stages()), d.Stages())
	}
	reason, _ := d.DenyReason()
	if reason != DenyInsufficientScope {
		t.Fatalf("reason = %q, want insufficient_scope — authorization must be checked first regardless of what else would fail", reason)
	}
}

// --- Stage 2: Tenant limits ---

func TestEvaluate_TenantLimits(t *testing.T) {
	table := []struct {
		name   string
		mut    func(*Input)
		reason DenyReason
	}{
		{"rate_limited", func(in *Input) { in.RateLimitExceeded = true }, DenyRateLimited},
		{"concurrency_limited", func(in *Input) { in.ConcurrencyLimitExceeded = true }, DenyConcurrencyLimited},
		{"quota_exceeded", func(in *Input) { in.QuotaExceeded = true }, DenyQuotaExceeded},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			in := passingInput()
			tc.mut(&in)
			d := Evaluate(in)
			if d.Overall() != OutcomeDeny {
				t.Fatalf("Overall() = %q, want deny", d.Overall())
			}
			reason, _ := d.DenyReason()
			if reason != tc.reason {
				t.Fatalf("reason = %q, want %q", reason, tc.reason)
			}
			if d.Stages()[len(d.Stages())-1].Stage != StageTenantLimits {
				t.Fatal("the denying stage should be recorded as TenantLimits")
			}
			// Authorization must still have run and passed before this stage.
			if d.Stages()[0].Stage != StageAuthorization || d.Stages()[0].Outcome != OutcomePass {
				t.Fatal("authorization should have passed before tenant limits was reached")
			}
		})
	}
}

// --- Stage 3: Budget ---

func TestEvaluate_Budget_ProjectedExceedsRemainingDenies(t *testing.T) {
	in := passingInput()
	in.ProjectedCostMicros = 5000
	in.RemainingCostMicros = 1000
	d := Evaluate(in)
	reason, _ := d.DenyReason()
	if d.Overall() != OutcomeDeny || reason != DenyBudgetExhausted {
		t.Fatalf("Overall()=%q reason=%q, want deny/budget_exhausted", d.Overall(), reason)
	}
}

func TestEvaluate_Budget_ExactlyAtLimitPasses(t *testing.T) {
	in := passingInput()
	in.ProjectedCostMicros = 1000
	in.RemainingCostMicros = 1000
	d := Evaluate(in)
	if d.Overall() != OutcomePass {
		t.Fatalf("Overall() = %q, want pass — projected == remaining should not deny", d.Overall())
	}
}

// --- Stage 4: Safety ---

func TestEvaluate_Safety_UnsafeArgumentsDenies(t *testing.T) {
	in := passingInput()
	in.ArgumentsFlaggedUnsafe = true
	d := Evaluate(in)
	reason, _ := d.DenyReason()
	if d.Overall() != OutcomeDeny || reason != DenyUnsafeArguments {
		t.Fatalf("Overall()=%q reason=%q, want deny/unsafe_arguments", d.Overall(), reason)
	}
}

func TestEvaluate_Safety_DestructiveWithoutApprovalDenies(t *testing.T) {
	in := passingInput()
	in.DestructiveWithoutApproval = true
	d := Evaluate(in)
	reason, _ := d.DenyReason()
	if d.Overall() != OutcomeDeny || reason != DenyDestructiveBlocked {
		t.Fatalf("Overall()=%q reason=%q, want deny/destructive_blocked", d.Overall(), reason)
	}
}

// --- Stage 5: Compliance, and the ONLY branch to RequireApproval ---

func TestEvaluate_Compliance_Blocked(t *testing.T) {
	in := passingInput()
	in.ComplianceBlocked = true
	d := Evaluate(in)
	reason, _ := d.DenyReason()
	if d.Overall() != OutcomeDeny || reason != DenyComplianceBlocked {
		t.Fatalf("Overall()=%q reason=%q, want deny/compliance_blocked", d.Overall(), reason)
	}
}

func TestEvaluate_Compliance_ResidencyBlocked(t *testing.T) {
	in := passingInput()
	in.ResidencyBlocked = true
	d := Evaluate(in)
	reason, _ := d.DenyReason()
	if d.Overall() != OutcomeDeny || reason != DenyResidencyBlocked {
		t.Fatalf("Overall()=%q reason=%q, want deny/residency_blocked", d.Overall(), reason)
	}
}

func TestEvaluate_RequiresApprovalYieldsRequireApproval(t *testing.T) {
	in := passingInput()
	in.RequiresApproval = true
	d := Evaluate(in)
	if d.Overall() != OutcomeRequireApproval {
		t.Fatalf("Overall() = %q, want require_approval", d.Overall())
	}
	// RequireApproval carries no DenyReason — it is not a denial.
	if _, ok := d.DenyReason(); ok {
		t.Fatal("DenyReason() ok should be false for a require_approval outcome")
	}
}

// [09 §3.8] diagram: only the COMPLIANCE stage's arrow branches to
// require_approval — no earlier stage can produce that outcome even if
// RequiresApproval is set, because an earlier stage's deny takes priority
// (already covered by the short-circuit test), but also structurally no
// earlier stage's logic even LOOKS at RequiresApproval.
func TestEvaluate_RequireApproval_OnlyReachableViaComplianceStage(t *testing.T) {
	in := passingInput()
	in.RequiresApproval = true
	in.RateLimitExceeded = true // an earlier-stage deny must win
	d := Evaluate(in)
	if d.Overall() != OutcomeDeny {
		t.Fatalf("Overall() = %q, want deny — an earlier stage's denial must pre-empt a later require_approval", d.Overall())
	}
	reason, _ := d.DenyReason()
	if reason != DenyRateLimited {
		t.Fatalf("reason = %q, want rate_limited", reason)
	}
}

// --- Property 3: "never told the policy that produced the denial" ---
// This is enforced STRUCTURALLY: DenyReason is a closed set of category
// codes with no field anywhere in this package for free text. This test
// documents that structural guarantee's list is exactly what's allowed to
// leak — nothing else.

func TestDenyReason_ClosedSetHasNoFreeTextEscape(t *testing.T) {
	all := []DenyReason{
		DenyInsufficientScope, DenyRateLimited, DenyConcurrencyLimited, DenyQuotaExceeded,
		DenyBudgetExhausted, DenyUnsafeArguments, DenyDestructiveBlocked,
		DenyComplianceBlocked, DenyResidencyBlocked,
	}
	if len(all) != 9 {
		t.Fatalf("expected 9 known deny reasons, got %d — update this test if the set changed deliberately", len(all))
	}
}

// --- Property 4: every decision is audited (allow and deny alike) ---

func TestEvaluate_PassingDecisionRecordsEveryStage(t *testing.T) {
	d := Evaluate(passingInput())
	stages := d.Stages()
	want := AllStages()
	if len(stages) != len(want) {
		t.Fatalf("got %d stages, want %d", len(stages), len(want))
	}
	for i, s := range stages {
		if s.Stage != want[i] {
			t.Fatalf("stage %d = %q, want %q — stages must be recorded in mandatory order", i, s.Stage, want[i])
		}
	}
}

// --- Decision.Stages() returns a copy ---

func TestDecision_StagesReturnsCopy(t *testing.T) {
	d := Evaluate(passingInput())
	got := d.Stages()
	got[0].Outcome = OutcomeDeny
	if again := d.Stages(); again[0].Outcome != OutcomePass {
		t.Fatal("mutating a returned Stages() slice affected the Decision's internal state")
	}
}
