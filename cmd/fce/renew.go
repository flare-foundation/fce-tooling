package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/fce-tooling/internal/machine"
	"github.com/flare-foundation/fce-tooling/internal/stack"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinemanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/operationfees"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/verification"
)

// teeStatusName is MachineManager's TeeStatus, in order.
var teeStatusName = [...]string{"none", "initialized", "production", "suspended", "paused", "banned"}

func renewCmd(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("renew", flag.ContinueOnError)
	var f chainFlags
	f.add(fs, true)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(fs.Args()) != 1 || !common.IsHexAddress(fs.Args()[0]) {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	fmt.Println("fce", version())
	c, err := chain.Dial(ctx, f.chain, f.rpc)
	if err != nil {
		return startErr(err)
	}
	s := &session{c: c}
	defer s.close()
	fmt.Printf("chain %s (%s), FlareTeeManager %s\n", s.c.Name, s.c.ID, s.c.Manager)
	if s.w, err = chain.Open(f.account, f.keystore, f.passwordFile); err != nil {
		return startErr(err)
	}
	fmt.Printf("account %s\n", s.w.Address)
	if err := s.renew(ctx, common.HexToAddress(fs.Args()[0])); err != nil {
		fmt.Printf("FAIL  %s\n", indent(err))
		return 1
	}
	return 0
}

// renew extends the availability lease of a machine already in production.
// Any account can call it. The new end is the proof's time plus the chain's
// availability duration; time left on the current lease is not added.
func (s *session) renew(ctx context.Context, teeID common.Address) error {
	p, err := s.renewal(ctx, teeID)
	if err != nil {
		return err
	}
	c, err := p.requestAttestation(ctx)
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		err := p.renewOnce(ctx, c)
		if !errors.Is(err, errChallengeExpired) || try == 3 {
			return err
		}
		// requestTeeAttestation reuses a challenge until it expires
		expires := c.at.Add(p.validity)
		fmt.Printf("WARN  %v; asking for a new challenge once it expires, at %s\n", err, expires.Format(time.TimeOnly))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(expires) + 5*time.Second):
		}
		next, err := p.requestAttestation(ctx)
		if err != nil {
			return err
		}
		if next.value == c.value {
			return fmt.Errorf("requestTeeAttestation reused challenge %s", c.value)
		}
		c = next
	}
}

// renewal is the production flow pointed at a machine already registered.
func (s *session) renewal(ctx context.Context, teeID common.Address) (*production, error) {
	mm, err := machinemanager.NewMachineManager(s.c.Manager, s.c.Client)
	if err != nil {
		return nil, err
	}
	a, err := machinemanager.MachineManagerMetaData.GetAbi()
	if err != nil {
		return nil, err
	}
	status, err := mm.GetTeeMachineStatus(s.call(ctx), teeID)
	if err != nil {
		return nil, fmt.Errorf("reading machine %s: %w", teeID, chain.Explain(err, a))
	}
	if status != statusProduction {
		return nil, fmt.Errorf("machine %s is %s; confirmAvailability extends one in production", teeID, teeStatus(status))
	}
	m, err := mm.GetTeeMachine(s.call(ctx), teeID)
	if err != nil {
		return nil, fmt.Errorf("reading machine %s: %w", teeID, chain.Explain(err, a))
	}
	if m.Url == "" {
		return nil, fmt.Errorf("machine %s has no proxy URL", teeID)
	}
	v, err := verification.NewVerification(s.c.Manager, s.c.Client)
	if err != nil {
		return nil, err
	}
	fees, err := operationfees.NewOperationFeesCaller(s.c.Manager, s.c.Client)
	if err != nil {
		return nil, err
	}
	settings, err := v.GetSettings(s.call(ctx))
	if err != nil {
		return nil, fmt.Errorf("reading the verification settings: %w", err)
	}
	valid, err := v.GetAvailabilityCheckValidity(s.call(ctx), teeID)
	if err != nil {
		return nil, fmt.Errorf("reading machine %s's availability: %w", teeID, err)
	}
	fmt.Printf("machine %s\nproxy %s\nlease until %s\n", teeID, m.Url, unixTime(valid.EndTs))
	id, proxy := teeID, m.TeeProxyId
	return &production{
		s:        s,
		local:    machine.New(m.Url, 10*time.Second),
		state:    &stack.State{TeeID: &id, ProxyID: &proxy},
		mm:       mm,
		v:        v,
		fees:     fees,
		validity: time.Duration(settings.ChallengeValidityDurationSeconds.Int64()) * time.Second,
	}, nil
}

func teeStatus(n uint8) string {
	if int(n) < len(teeStatusName) {
		return teeStatusName[n]
	}
	return fmt.Sprintf("%d", n)
}

func unixTime(sec uint64) string {
	if sec == 0 {
		return "none"
	}
	return time.Unix(int64(sec), 0).UTC().Format(time.RFC3339) //nolint:gosec // chain timestamps fit int64
}

// renewOnce takes one challenge through confirmAvailability.
func (p *production) renewOnce(ctx context.Context, c challenge) error {
	if err := p.waitAttestation(ctx, c.id, c.at.Add(p.validity/2)); err != nil {
		return err
	}
	proof, err := p.availability(ctx, c.id, c.at.Add(p.validity))
	if err != nil {
		return err
	}
	return p.confirm(ctx, proof)
}

// confirm submits the availability proof for a machine already in production.
func (p *production) confirm(ctx context.Context, proof machinemanager.ITeeAvailabilityCheckProof) error {
	if _, err := p.send(ctx, "confirmAvailability", nil, nil, func(o *bind.TransactOpts) (*types.Transaction, error) {
		return p.v.ConfirmAvailability(o, machine.ConfirmProof(proof))
	}); err != nil {
		if strings.Contains(err.Error(), "ChallengeExpired") {
			return fmt.Errorf("%w: %v", errChallengeExpired, err)
		}
		return err
	}
	valid, err := p.v.GetAvailabilityCheckValidity(p.s.call(ctx), *p.state.TeeID)
	if err != nil {
		return fmt.Errorf("reading machine %s's availability: %w", *p.state.TeeID, err)
	}
	stepOK("renew", "machine %s until %s", *p.state.TeeID, unixTime(valid.EndTs))
	return nil
}
