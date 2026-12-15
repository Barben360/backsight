// Command macoschain prepares the server of scripts/macos-chain.sh: a bare
// Hindsight, which no backsight installed. It creates the bank as backsight
// sets it and gives the server its id, then writes the connection token a
// client joins it with, as `backsight server token --out` does on a host.
//
//	macoschain -url <http://127.0.0.1:port> -bank <id> -key-file <file> -out <file>
//
// The key is read from a file and the token goes to one (mode 0600):
// neither is ever an argument or printed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/token"
)

func main() {
	url := flag.String("url", "", "the server's address")
	bank := flag.String("bank", "", "the bank to create")
	keyFile := flag.String("key-file", "", "the file holding the server's API key")
	out := flag.String("out", "", "the file the connection token is written to")
	flag.Parse()
	if err := run(context.Background(), *url, *bank, *keyFile, *out); err != nil {
		fmt.Fprintln(os.Stderr, "macoschain:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, url, bank, keyFile, out string) error {
	if url == "" || bank == "" || keyFile == "" || out == "" {
		return errors.New("-url, -bank, -key-file and -out are all needed")
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(string(raw))
	cl, err := hindsight.New(url, key, 60*time.Second)
	if err != nil {
		return err
	}
	if _, err := server.ApplyBank(ctx, cl, bank, "", true, server.Zone{}); err != nil {
		return fmt.Errorf("the bank: %w", err)
	}
	id, err := retain.EnsureServerID(ctx, cl, bank)
	if err != nil {
		return fmt.Errorf("the server id: %w", err)
	}
	tok := token.Token{URL: url, Bank: bank, APIKey: key, ServerID: id, HindsightVersion: server.PinnedVersion(),
		LLM: token.LLM{Provider: "mock", Model: "mock-model", Currency: "USD"}}
	return os.WriteFile(out, []byte(token.Encode(tok)+"\n"), 0o600)
}
