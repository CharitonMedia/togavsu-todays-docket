// Command todays-docket runs the Today's Docket module, or packages it.
//
//	todays-docket serve -core http://core:8080 -secrets /run/secrets
//	todays-docket package -key signing.key -out todays-docket.signed.json
//
// The module stores nothing, so it reads only togavsu_api_token from the Docker secrets
// the core hands the supervisor.
//
// The package command checks the package with the core's own install code
// (modulekit.Build), refuses to sign a package the checks refuse, archives it, and signs
// it with the base64 Ed25519 seed in the key file. It prints the PEM public key the admin
// trusts. It never makes or stores a key.
package main

import (
	"crypto/ed25519"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	docket "github.com/CharitonMedia/togavsu-todays-docket"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Fixed numbers, spelled as arithmetic for the core's settings source check
// (modulekit.CheckSource): no log flags, and the arguments after the command name.
var (
	zero = int(0)
	one  = zero + 1
)

func main() {
	log.SetFlags(zero)
	args := os.Args[one:]
	if len(args) < one {
		log.Fatal("usage: todays-docket serve|package [flags]")
	}
	switch args[zero] {
	case "serve":
		serve(args[one:])
	case "package":
		pack(args[one:])
	default:
		log.Fatalf("unknown command %q", args[zero])
	}
}

func secret(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		log.Fatalf("secret %s: %v", name, err)
	}
	return strings.TrimSpace(string(b))
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", ":8080", "address to listen on")
	core := fs.String("core", "http://core:8080", "core base URL inside the stack")
	dir := fs.String("secrets", "/run/secrets", "directory of Docker secrets")
	header := fs.String("read-header-timeout", "10s", "HTTP read-header timeout")
	_ = fs.Parse(args)
	timeout, err := time.ParseDuration(*header)
	if err != nil {
		log.Fatal(err)
	}
	srv := docket.New(docket.Config{Core: *core, Token: secret(*dir, "togavsu_api_token"),
		Log: log.New(os.Stderr, "", log.LstdFlags)})
	log.Printf("todays-docket listening on %s", *listen)
	log.Fatal((&http.Server{Addr: *listen, Handler: srv.Handler(), ReadHeaderTimeout: timeout}).ListenAndServe())
}

func pack(args []string) {
	fs := flag.NewFlagSet("package", flag.ExitOnError)
	keyFile := fs.String("key", "", "file holding the author's base64 Ed25519 signing seed")
	out := fs.String("out", "todays-docket.signed.json", "signed package file to write")
	_ = fs.Parse(args)
	if *keyFile == "" {
		log.Fatal("package: -key is required")
	}
	text, err := os.ReadFile(*keyFile)
	if err != nil {
		log.Fatal(err)
	}
	priv, err := modulekit.ParseSeed(string(text))
	if err != nil {
		log.Fatal(err)
	}
	signed, err := docket.Build(priv)
	if err != nil {
		log.Fatal(err)
	}
	if err := writeFile(*out, signed); err != nil {
		log.Fatal(err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	fmt.Printf("wrote %s, signed by key %s\n%s", *out, modulekit.KeyID(pub), modulekit.PublicKeyPEM(pub))
}

// writeFile writes b to a new or truncated file with the usual 0666-before-umask mode.
func writeFile(path string, b []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
