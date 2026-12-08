package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/flare-foundation/fce-tooling/conformance"
)

func TestCommandMode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args []string
		want bool
	}{
		{[]string{"./template"}, false},
		{[]string{"-env", "A=B", "./template", "./examples/sign"}, false},
		{[]string{"--", "./extension"}, true},
		{[]string{"-fixtures", "f", "-env", "A=B", "--", "./extension", "-x"}, true},
		{[]string{"-i-know-what-im-doing", "--", "./extension"}, true},
		{[]string{"-i-know-what-im-doing", "./template"}, false},
		{[]string{"./template", "--", "x"}, false},
	}
	for _, tt := range tests {
		var cfg conformance.Config
		fs, _, _ := conformanceFlags(&cfg)
		require.NoError(t, fs.Parse(tt.args))
		assert.Equal(t, tt.want, commandMode(tt.args, fs.Args()), tt.args)
	}
}

func TestIndent(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "a\n      b\n      c", indent(errors.Join(errors.New("a"), errors.New("b\nc"))))
}

func TestPrintChecks(t *testing.T) {
	t.Parallel()
	checks := []check{
		{name: "fine"},
		{name: "required", err: assert.AnError},
		{name: "recommended", advice: assert.AnError},
		{name: "both", err: assert.AnError, advice: assert.AnError},
	}
	assert.Equal(t, tally{total: 4, failed: 3, recommended: 1}, printChecks(checks, false))
	assert.Equal(t, tally{total: 4, failed: 2, warned: 1}, printChecks(checks, true))
	assert.True(t, printChecks(checks[2:3], true).ok())
	assert.False(t, printChecks(checks[2:3], false).ok())
}

func TestRedact(t *testing.T) {
	t.Parallel()
	const key = "s3cr3t-api-key"
	cl, err := ethclient.DialContext(context.Background(), "http://127.0.0.1:1/ext/"+key)
	require.NoError(t, err)
	defer cl.Close()
	_, rpcErr := cl.ChainID(context.Background())
	require.Error(t, rpcErr)
	require.ErrorContains(t, rpcErr, key, "go-ethereum quotes the URL")

	wrapped := fmt.Errorf("reading the machine paths: %w", rpcErr)
	for _, err := range []error{wrapped, errors.Join(errors.New("first"), wrapped)} {
		msg := redact(err)
		assert.NotContains(t, msg, key)
		assert.Contains(t, msg, "reading the machine paths: Post: ")
		assert.Contains(t, msg, "connection refused")
		assert.NotContains(t, indent(err), key)
	}

	// a tool's output echoing a session's RPC
	rpcURLs.Store("https://rpc.example/"+key+"-forge", true)
	msg := redact(errors.New("forge script: error sending request for url (https://rpc.example/" + key + "-forge)"))
	assert.NotContains(t, msg, key)
	assert.Contains(t, msg, "(<rpc>)")
}
