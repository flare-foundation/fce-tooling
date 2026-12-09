package main

import (
	"bytes"
	"context"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/fce-tooling/internal/record"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinemanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/verification"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLive runs a copy of the scaffold's template end to end on Coston2:
// deploy, add-version -test, governance, run -detach behind a quick tunnel,
// send, direct, renew and stop. It sends real transactions signed with the keystore
// FCE_LIVE_KEYSTORE (password in FCE_LIVE_PASSWORD_FILE), and fcc-proxy reads
// the chain through the RPC, or from the indexer database FCE_LIVE_INDEXER_DB
// names if set; make test-live runs it.
func TestLive(t *testing.T) {
	ks := os.Getenv("FCE_LIVE_KEYSTORE")
	if ks == "" {
		t.Skip("FCE_LIVE_KEYSTORE unset; make test-live runs this")
	}
	pw := os.Getenv("FCE_LIVE_PASSWORD_FILE")
	require.NotEmpty(t, pw, "FCE_LIVE_PASSWORD_FILE")
	ctx := t.Context()
	root := copyScaffold(t, scaffoldDir(t))
	ext := filepath.Join(root, "template")
	w, err := chain.Open("", ks, pw)
	require.NoError(t, err)
	owner := w.Address
	w.Close()

	key := []string{"-chain", "coston2", "-keystore", ks, "-password-file", pw}
	fce := func(cmd string, flags []string, rest ...string) (int, string) {
		args := append(append(append([]string{cmd}, flags...), ext), rest...)
		var code int
		out := capture(t, func() { code = run(ctx, args) })
		return code, out
	}
	require.Equal(t, 0, run(ctx, append(append([]string{"deploy"}, key...), ext)))
	require.Equal(t, 0, run(ctx, append(append([]string{"add-version"}, key...), "-test", ext)))
	require.Equal(t, 0, run(ctx, append(append([]string{"governance"}, key...), "-signers", owner.Hex(), "-threshold", "1", ext)))

	t.Cleanup(func() {
		// stops a run the test left behind; nothing to do after its own stop
		_ = run(context.Background(), append(append([]string{"stop"}, key...), ext))
	})
	runArgs := append(append([]string{"run"}, key...), "-detach")
	if db := os.Getenv("FCE_LIVE_INDEXER_DB"); db != "" {
		runArgs = append(runArgs, "-indexer-db", db)
	}
	require.Equal(t, 0, run(ctx, append(runArgs, ext)))

	code, out := fce("send", key, "myCommand(bytes)", hexutil.Encode([]byte("hello")))
	require.Equal(t, 0, code, out)
	// the template echoes abi.encode(sender, message)
	args := abi.Arguments{{Type: mustType(t, "address")}, {Type: mustType(t, "bytes")}}
	want, err := args.Pack(owner, []byte("hello"))
	require.NoError(t, err)
	assert.Contains(t, out, "data "+hexutil.Encode(want))

	code, out = fce("direct", []string{"-chain", "coston2"}, "MY_EXTENSION", "MY_DIRECT_COMMAND", hexutil.Encode([]byte(`{"message":"hello"}`)))
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "data "+hexutil.Encode([]byte(`{"message":"hello"}`)))

	tee, lease := liveMachine(t, root)
	renew := func() (int, string) {
		var code int
		out := capture(t, func() { code = run(ctx, append(append([]string{"renew"}, key...), tee.Hex())) })
		return code, out
	}
	before, err := lease()
	require.NoError(t, err)
	code, out = renew()
	require.Equal(t, 0, code, out)
	// a renewal minutes after toProduction moves the end by those minutes; the RPC may lag behind the receipt
	require.Eventually(t, func() bool { end, err := lease(); return err == nil && end > before }, 30*time.Second, 2*time.Second, "the lease didn't move")
	after, err := lease()
	require.NoError(t, err)
	assert.Contains(t, out, "ok    renew: machine "+tee.Hex()+" until "+unixTime(after))

	code, out = fce("stop", key)
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "paused")

	code, out = renew()
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "is paused")
}

// liveMachine is the one machine in production of the extension TestLive
// deployed, and a reader of its lease end.
func liveMachine(t *testing.T, root string) (common.Address, func() (uint64, error)) {
	t.Helper()
	c, err := chain.Dial(t.Context(), "coston2", "")
	require.NoError(t, err)
	t.Cleanup(c.Close)
	rec, err := record.Load(record.Path(root, "template", c.Name))
	require.NoError(t, err)
	require.NotNil(t, rec.ExtensionID)
	call := &bind.CallOpts{Context: t.Context()}
	mm, err := machinemanager.NewMachineManagerCaller(c.Manager, c.Client)
	require.NoError(t, err)
	active, err := mm.GetActiveTeeMachines(call, new(big.Int).SetUint64(*rec.ExtensionID))
	require.NoError(t, err)
	require.Len(t, active.TeeIds, 1)
	v, err := verification.NewVerificationCaller(c.Manager, c.Client)
	require.NoError(t, err)
	tee := active.TeeIds[0]
	return tee, func() (uint64, error) {
		valid, err := v.GetAvailabilityCheckValidity(call, tee)
		return valid.EndTs, err
	}
}

func mustType(t *testing.T, s string) abi.Type {
	t.Helper()
	typ, err := abi.NewType(s, "", nil)
	require.NoError(t, err)
	return typ
}

// capture returns what f prints to stdout, and passes it through.
func capture(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = w
	var b bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.MultiWriter(&b, stdout), r)
		close(done)
	}()
	f()
	os.Stdout = stdout
	require.NoError(t, w.Close())
	<-done
	return strings.TrimSpace(b.String())
}
