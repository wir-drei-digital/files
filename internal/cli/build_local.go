//go:build !proxyonly

package cli

// proxyOnlyBuild is false: this build can sign in (local mode) and also
// runs in proxy mode when FILES_MODE=proxy.
const proxyOnlyBuild = false
