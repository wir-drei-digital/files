//go:build proxyonly

package cli

// proxyOnlyBuild forces proxy mode. This build links no keychain, no MSAL
// and no sign-in, and never sets Authorization.
const proxyOnlyBuild = true
