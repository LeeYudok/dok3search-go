package main

import "testing"

func TestSyntheticParitySuites(t *testing.T) {
	for _, suite := range []string{"default", "korean"} {
		t.Run(suite, func(t *testing.T) {
			rep, err := runSyntheticSuite(suite, 2, 20, 5)
			if err != nil {
				t.Fatalf("runSyntheticSuite(%s): %v", suite, err)
			}
			if rep.RecallAt5 != 1.0 {
				t.Errorf("%s Recall@5 = %.4f, want 1.0000", suite, rep.RecallAt5)
			}
			if rep.MRRAt5 != 1.0 {
				t.Errorf("%s MRR@5 = %.4f, want 1.0000", suite, rep.MRRAt5)
			}
			if rep.ACLViolations != 0 {
				t.Errorf("%s ACLViolations = %d, want 0", suite, rep.ACLViolations)
			}
			if rep.ACLMetadataViolations != 0 {
				t.Errorf("%s ACLMetadataViolations = %d, want 0", suite, rep.ACLMetadataViolations)
			}
			if rep.AuthorizedCases != rep.TotalCases {
				t.Errorf("%s AuthorizedCases = %d/%d", suite, rep.AuthorizedCases, rep.TotalCases)
			}
			for _, lc := range rep.LoadByCase {
				if lc.Load.Errors != 0 {
					t.Errorf("%s case %s errors = %d", suite, lc.ID, lc.Load.Errors)
				}
			}
		})
	}
}
