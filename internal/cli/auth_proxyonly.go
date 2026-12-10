//go:build proxyonly

package cli

import (
	"github.com/spf13/cobra"

	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/httpx"
)

// The proxyonly build holds no credential: there is nothing to read, sign
// or store.

func (a *app) credentialInfo(string, *config.Account) (string, bool) { return "", false }

func (a *app) signer(string, *config.Account) (httpx.Signer, error) { return nil, nil }

func (a *app) login(*cobra.Command, string, *config.Account, loginOpts) error {
	return errs.New(errs.Refused, "proxyonly_build")
}

func (a *app) logout(*cobra.Command, string, *config.Account) error {
	return errs.New(errs.Refused, "proxyonly_build")
}
