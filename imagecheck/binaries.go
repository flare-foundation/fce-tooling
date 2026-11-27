package imagecheck

import (
	"fmt"
	"runtime/debug"
)

const (
	fccNodeModule  = "github.com/flare-foundation/fcc-node"
	launcherModule = "github.com/flare-foundation/fce-launcher"
)

// launcherResult checks that the ENTRYPOINT runs the scaffold's launcher, whose path a fork keeps.
func launcherResult(bi *debug.BuildInfo) Result {
	r := Result{Name: "binaries: the ENTRYPOINT runs the launcher"}
	if bi.Path != launcherModule {
		r.Advice = fmt.Errorf("it runs %s, not %s", bi.Path, launcherModule)
	}
	return r
}

// goModule is a module as go list -m -json reports it.
type goModule struct {
	Path    string
	Version string
	Sum     string
}

// fccNodeResult checks the image's fcc-node against want, go.mod's requirement.
func fccNodeResult(bi *debug.BuildInfo, want *goModule) Result {
	r := Result{Name: "binaries: fcc-node at go.mod's version"}
	m := bi.Main
	switch {
	case want == nil:
		r.Advice = fmt.Errorf("go.mod doesn't require %s", fccNodeModule)
	case bi.Path != fccNodeModule+"/cmd/extension":
		r.Advice = fmt.Errorf("--node runs %s, not %s/cmd/extension", bi.Path, fccNodeModule)
	case m.Version != want.Version || m.Sum != want.Sum:
		r.Advice = fmt.Errorf("the image's fcc-node is %s %s %s, go.mod requires %s %s",
			m.Path, m.Version, m.Sum, want.Version, want.Sum)
	}
	return r
}
