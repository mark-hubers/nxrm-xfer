package main

import "testing"

// Which 1Password account an op:// reference is read from. A person with two
// accounts had no way to pick one for a run: the only setting was the one
// built into the binary. The environment now wins, then the built-in value,
// then nothing - and with nothing, op uses the account it is signed in to.
func TestOnePasswordAccountPrecedence(t *testing.T) {
	old := defaultOnePasswordAccount
	defer func() { defaultOnePasswordAccount = old }()

	const builtIn = "https://built-in.1password.com"
	const fromEnv = "https://from-env.1password.com"

	cases := []struct {
		name, builtIn, env, want string
	}{
		{"nothing set", "", "", ""},
		{"built-in only", builtIn, "", builtIn},
		{"environment only", "", fromEnv, fromEnv},
		{"environment wins over built-in", builtIn, fromEnv, fromEnv},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defaultOnePasswordAccount = c.builtIn
			t.Setenv("NXRM_XFER_OP_ACCOUNT", c.env)
			if got := onePasswordAccount(); got != c.want {
				t.Errorf("account = %q, want %q", got, c.want)
			}
		})
	}
}
