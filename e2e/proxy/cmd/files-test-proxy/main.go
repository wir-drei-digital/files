// Command files-test-proxy runs the test proxy for files' proxy mode.
//
//	FILES_TEST_PROXY_SECRET=<app password> files-test-proxy \
//	    -listen 127.0.0.1:8443 -upstream http://localhost:8080 -login agent
//
// The secret comes from the environment, never from an argument. With
// -cert and -key it serves TLS; the client then trusts the certificate
// through SSL_CERT_FILE.
package main

import (
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"

	"github.com/wir-drei-digital/files/e2e/proxy"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8443", "address to listen on")
	upstream := flag.String("upstream", "", "the storage's real address")
	login := flag.String("login", "", "the login the credential belongs to")
	perMinute := flag.Int("per-minute", 0, "requests per minute before throttling (0: no cap)")
	cert := flag.String("cert", "", "TLS certificate (PEM)")
	key := flag.String("key", "", "TLS key (PEM)")
	flag.Parse()
	up, err := url.Parse(*upstream)
	if err != nil || up.Host == "" || *login == "" {
		log.Fatal("files-test-proxy: -upstream and -login are required")
	}
	p := proxy.New(proxy.Config{
		Upstream: up, Login: *login, Secret: os.Getenv("FILES_TEST_PROXY_SECRET"), PerMinute: *perMinute,
	})
	log.Printf("files-test-proxy: %s -> %s", *listen, up.Host)
	if *cert != "" {
		log.Fatal(http.ListenAndServeTLS(*listen, *cert, *key, p))
	}
	log.Fatal(http.ListenAndServe(*listen, p))
}
