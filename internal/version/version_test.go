package version

import "testing"

func TestResolve(t *testing.T) {
	for _, c := range []struct{ linked, module, want string }{
		{"1.2.3", "v9.9.9", "1.2.3"},
		{dev, "v1.4.0", "1.4.0"},
		{dev, "v0.0.0-20261005141603-860f370dd355+dirty", "0.0.0-20261005141603-860f370dd355+dirty"},
		{dev, "(devel)", dev},
		{dev, "", dev},
	} {
		if got := resolve(c.linked, c.module); got != c.want {
			t.Errorf("resolve(%q, %q) = %q, want %q", c.linked, c.module, got, c.want)
		}
	}
}
