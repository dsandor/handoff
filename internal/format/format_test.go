package format

import "testing"

func TestSafeThreadID(t *testing.T) {
	for _, ok := range []string{"t_01a2b8420b08_aee343", "t_0_a"} {
		if !SafeThreadID(ok) {
			t.Fatalf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "../evil", "t_../../x", "t_01a2_ae/..", "t_01a2_aee343.md", "h_01a2b8420b08_aee343", "t_01A2_AE", "t_01a2_ae\n"} {
		if SafeThreadID(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
}
