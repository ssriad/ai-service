// Command spike runs the SPIKE-01 capability-descriptor evaluation.
//
// Two modes:
//
//	validate    — check descriptors and goal sets against A6 §6 and §7.2
//	run         — evaluate a split under one condition and ablation
//
// Calibration (SPIKE-01 §18.3) uses the deterministic embedder and selector
// and needs no credentials, no network, and no spend. Its purpose is to drive
// M7 to zero and shake out harness defects before any real domain data exists.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"descriptorspike/internal/catalogue"
	"descriptorspike/internal/descriptor"
	"descriptorspike/internal/goals"
	"descriptorspike/internal/model"
	"descriptorspike/internal/presenter"
	"descriptorspike/internal/provider"
	"descriptorspike/internal/report"
	"descriptorspike/internal/scoring"
)

const harnessVersion = "spike-harness/0.1.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "validate":
		os.Exit(cmdValidate(os.Args[2:]))
	case "run":
		os.Exit(cmdRun(os.Args[2:]))
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `spike — SPIKE-01 capability descriptor validation harness

  spike validate -corpus DIR [-corpus DIR ...]
      Validate descriptors (A6 §6) and goal mix (SPIKE-01 §7.2).
      Run this before anything else; it is cheap and catches authoring errors.

  spike run -corpus DIR [-corpus DIR ...] [flags]
      -split      dev | holdout          (default dev)
      -condition  single | merged        (default merged)
      -ablation   full|A1_no_disambiguation|A2_no_effects|
                  A3_no_examples|A4_free_text_only|A5_no_structural_filter
      -topn       candidates presented   (default 10)
      -reps       repetitions per goal   (default 1)
      -out        results file           (default stdout)
      -selector   calibration|openai|anthropic  (default calibration)
      -embedder   hash|openai                    (default hash)
      -cache      response cache dir             (default .spike-cache)

  Calibration is the default: deterministic embedder and selector, offline,
  free. A real run wires a provider Selector in place of the calibration one.
`)
}

func cmdValidate(args []string) int {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	corpora := multiFlag{}
	fs.Var(&corpora, "corpus", "corpus directory (repeatable)")
	_ = fs.Parse(args)

	if len(corpora) == 0 {
		fmt.Fprintln(os.Stderr, "at least one -corpus is required")
		return 2
	}

	var allDesc []descriptor.Descriptor
	failed := false

	for _, dir := range corpora {
		ds, set, err := report.LoadDomain(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "load %s: %v\n", dir, err)
			return 1
		}
		allDesc = append(allDesc, ds...)

		fmt.Printf("── %s (%s): %d descriptors, %d goals\n", filepath.Base(dir), set.Domain, len(ds), len(set.Goals))

		for _, f := range descriptor.Validate(ds) {
			fmt.Printf("   %s\n", f)
			if !f.Advisory {
				failed = true
			}
		}
		for _, w := range set.ValidateMix() {
			fmt.Printf("   [mix] %s\n", w)
		}
	}

	// Cross-corpus: descriptor IDs must be globally unique, or M4's
	// cross-domain measurement is meaningless.
	seen := map[string]string{}
	for _, d := range allDesc {
		if prev, ok := seen[d.ID]; ok {
			fmt.Printf("   [ERROR] duplicate descriptor id %q in domains %s and %s\n", d.ID, prev, d.Domain)
			failed = true
		}
		seen[d.ID] = d.Domain
	}

	if failed {
		fmt.Println("\nVALIDATION FAILED — fix errors before running.")
		return 1
	}
	fmt.Println("\nValidation passed.")
	return 0
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	corpora := multiFlag{}
	fs.Var(&corpora, "corpus", "corpus directory (repeatable)")
	split := fs.String("split", "dev", "dev | holdout")
	condition := fs.String("condition", "merged", "single | merged")
	ablationName := fs.String("ablation", "full", "ablation name")
	topN := fs.Int("topn", 10, "candidates presented")
	reps := fs.Int("reps", 1, "repetitions per goal")
	devPct := fs.Int("devpct", 40, "percent of goals in the dev split")
	out := fs.String("out", "", "results file (default stdout)")
	selectorName := fs.String("selector", "calibration", "calibration | openai | anthropic")
	embedderName := fs.String("embedder", "hash", "hash | openai")
	cacheDir := fs.String("cache", ".spike-cache", "response cache directory (\"\" disables)")
	_ = fs.Parse(args)

	if len(corpora) == 0 {
		fmt.Fprintln(os.Stderr, "at least one -corpus is required")
		return 2
	}

	ab, ok := findAblation(*ablationName)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown ablation %q\n", *ablationName)
		return 2
	}

	var allDesc []descriptor.Descriptor
	var sets []goals.Set
	var mixWarnings []string

	for _, dir := range corpora {
		ds, set, err := report.LoadDomain(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "load %s: %v\n", dir, err)
			return 1
		}
		if fs := descriptor.Validate(ds); descriptor.HasErrors(fs) {
			fmt.Fprintf(os.Stderr, "%s: descriptor validation failed; run `spike validate` first\n", dir)
			return 1
		}
		set.Stratify(*devPct)
		mixWarnings = append(mixWarnings, set.ValidateMix()...)
		allDesc = append(allDesc, ds...)
		sets = append(sets, set)
	}

	// Guards run BEFORE provider construction, so a misconfigured run reports
	// the real problem rather than a missing-credentials error that hides it.
	//
	// SPIKE-01 §8.3 requires two providers so the result measures the schema
	// rather than one model. A holdout run with the calibration stub would be
	// a comparison against nothing, so it is refused rather than warned about.
	if *split == "holdout" && *selectorName == "calibration" {
		fmt.Fprintln(os.Stderr,
			"refusing: holdout with -selector=calibration would produce a meaningless result.\n"+
				"The calibration selector always picks rank 1 and makes no judgement.\n"+
				"Use -selector=openai or -selector=anthropic, or run -split=dev for harness work.")
		return 2
	}
	// The hash embedder has no semantics. Retrieval MECHANICS are exercised;
	// retrieval QUALITY is not, so ranking metrics would be noise.
	if *split == "holdout" && *embedderName == "hash" {
		fmt.Fprintln(os.Stderr,
			"refusing: holdout with -embedder=hash would produce meaningless ranking metrics.\n"+
				"The hash embedder is deterministic but semantically empty. Use -embedder=openai.")
		return 2
	}

	usage := &provider.Usage{}
	cache, err := provider.NewCache(*cacheDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	embedder, embedderLabel, err := buildEmbedder(*embedderName, cache, usage)
	if err != nil {
		fmt.Fprintf(os.Stderr, "embedder: %v\n", err)
		return 1
	}
	selector, selectorLabel, err := buildSelector(*selectorName, cache, usage)
	if err != nil {
		fmt.Fprintf(os.Stderr, "selector: %v\n", err)
		return 1
	}

	// Build the catalogue(s) for the requested condition.
	catalogues := map[string]*catalogue.Catalogue{}
	if *condition == "merged" {
		c, err := catalogue.New(allDesc, embedder, ab)
		if err != nil {
			fmt.Fprintf(os.Stderr, "index: %v\n", err)
			return 1
		}
		catalogues["*"] = c
	} else {
		for dom, ds := range catalogue.SplitDomains(allDesc) {
			c, err := catalogue.New(ds, embedder, ab)
			if err != nil {
				fmt.Fprintf(os.Stderr, "index %s: %v\n", dom, err)
				return 1
			}
			catalogues[dom] = c
		}
	}

	ctx := context.Background()
	var outcomes []scoring.Outcome

	for _, set := range sets {
		cat := catalogues["*"]
		if cat == nil {
			cat = catalogues[set.Domain]
		}
		if cat == nil {
			continue
		}

		for _, g := range set.Goals {
			if g.Split != *split {
				continue
			}
			label, ok := set.Labels[g.ID]
			if !ok {
				continue
			}

			for rep := 1; rep <= *reps; rep++ {
				cands, err := cat.Resolve(catalogue.Requirement{Query: g.Text}, *topN)
				if err != nil {
					fmt.Fprintf(os.Stderr, "resolve %s: %v\n", g.ID, err)
					return 1
				}

				prompt, err := presenter.Render(g.Text, cands)
				if err != nil {
					// An M7 leak is fatal: every downstream metric would be
					// measuring a different experiment (SPIKE-01 §3).
					fmt.Fprintf(os.Stderr, "\n%v\n", err)
					return 1
				}

				raw, err := selector(ctx, prompt.Text, rep, cands)
				if err != nil {
					fmt.Fprintf(os.Stderr, "select %s (rep %d): %v\n", g.ID, rep, err)
					return 1
				}

				o := scoring.Score(g, label, cands, presenter.ParseSelection(raw, cands))
				o.Condition, o.Ablation, o.Model, o.Rep = *condition, ab.Name, selectorLabel, rep
				o.PromptHash, o.PromptVersion = prompt.Hash, prompt.Version
				outcomes = append(outcomes, o)
			}
		}
	}

	if len(outcomes) == 0 {
		fmt.Fprintf(os.Stderr, "no goals matched split %q\n", *split)
		return 1
	}

	metrics := scoring.Aggregate(outcomes)

	sort.Strings(mixWarnings)
	prov := report.Provenance{
		DescriptorsHash: presenter.Fingerprint(allDesc),
		GoalsHash:       fingerprintSets(sets),
		HarnessVersion:  harnessVersion,
		PromptVersion:   presenter.PromptVersion,
		Embedder:        embedderLabel,
		Model:           selectorLabel,
		Condition:       *condition,
		Ablation:        ab.Name,
		Split:           *split,
		HoldoutRuns:     1,
		GeneratedAt:     time.Now(),
	}

	w := os.Stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "create %s: %v\n", *out, err)
			return 1
		}
		defer f.Close()
		w = f
	}
	report.Render(w, prov, metrics, mixWarnings)
	fmt.Fprintf(os.Stderr, "usage: %s\n", usage.Report())

	if metrics.M7Hallucination > 0 {
		return 1 // M7 non-zero is a harness defect; fail loudly
	}
	return 0
}

// selectFn is the harness's view of a model: prompt in, raw text out, with the
// repetition index so caching cannot silently collapse repetitions.
type selectFn func(ctx context.Context, prompt string, rep int, cands []catalogue.Candidate) (string, error)

func buildEmbedder(name string, cache *provider.Cache, usage *provider.Usage) (catalogue.Embedder, string, error) {
	switch name {
	case "hash":
		e := model.HashEmbedder{Dim: 256}
		return e, e.Name(), nil
	case "openai":
		o, err := provider.NewOpenAI(cache, usage)
		if err != nil {
			return nil, "", err
		}
		return o, o.EmbedName(), nil
	default:
		return nil, "", fmt.Errorf("unknown embedder %q (hash | openai)", name)
	}
}

func buildSelector(name string, cache *provider.Cache, usage *provider.Usage) (selectFn, string, error) {
	switch name {
	case "calibration":
		return func(ctx context.Context, prompt string, _ int, cands []catalogue.Candidate) (string, error) {
			s := model.RankSelector{
				Candidates: func() []catalogue.Candidate { return cands },
				SayNoneOn:  func(string) bool { return len(cands) == 0 },
			}
			return s.Select(ctx, prompt)
		}, "rank-deterministic", nil

	case "openai":
		o, err := provider.NewOpenAI(cache, usage)
		if err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, prompt string, rep int, _ []catalogue.Candidate) (string, error) {
			return o.SelectWithRep(ctx, prompt, rep)
		}, o.Name(), nil

	case "anthropic":
		a, err := provider.NewAnthropic(cache, usage)
		if err != nil {
			return nil, "", err
		}
		return func(ctx context.Context, prompt string, rep int, _ []catalogue.Candidate) (string, error) {
			return a.SelectWithRep(ctx, prompt, rep)
		}, a.Name(), nil

	default:
		return nil, "", fmt.Errorf("unknown selector %q (calibration | openai | anthropic)", name)
	}
}

func fingerprintSets(sets []goals.Set) string {
	if len(sets) == 1 {
		return sets[0].Fingerprint()
	}
	parts := make([]string, 0, len(sets))
	for _, s := range sets {
		parts = append(parts, s.Fingerprint())
	}
	sort.Strings(parts)
	joined := ""
	for _, p := range parts {
		joined += p
	}
	return joined
}

func findAblation(name string) (catalogue.Ablation, bool) {
	for _, a := range catalogue.AllAblations {
		if a.Name == name {
			return a, true
		}
	}
	return catalogue.Ablation{}, false
}

type multiFlag []string

func (m *multiFlag) String() string     { return fmt.Sprint(*m) }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
