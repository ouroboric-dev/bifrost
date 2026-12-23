// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
	"github.com/ouroboric-dev/gungnir/trackertest"
)

var (
	confToken = strings.Join([]string{"made-up", "github", "token", "0000"}, "-")
	confWrong = strings.Join([]string{"wrong", "made-up", "token"}, "-")
)

// confStates is the state word the setup seeds for each stage.
var confStates = map[string]string{
	"triage": "open", "ready": "ygg:ready", "active": "ygg:active", "review": "ygg:review",
	"done": "closed:completed", "dropped": "closed:not_planned",
}

var confMapped = []string{"open", "ygg:ready", "ygg:active", "ygg:review", "closed:completed", "closed:not_planned"}

var commentMarkerLine = regexp.MustCompile(`^<!-- ygg-comment-id=[0-9a-f]* -->$`)

type confSetup struct {
	fakes []*fakegithub.Fake
}

func (s *confSetup) last() (*fakegithub.Fake, error) {
	if len(s.fakes) == 0 {
		return nil, fmt.Errorf("nothing is seeded")
	}
	return s.fakes[len(s.fakes)-1], nil
}

func (s *confSetup) Seed(_ context.Context, req trackertest.SeedRequest) (trackertest.Seeded, error) {
	f := fakegithub.New()
	s.fakes = append(s.fakes, f)
	f.AddRepo("acme", "shop", nil)
	f.SetAdmin("acme", "shop", true)
	f.SetToken(confToken)
	var seeded trackertest.Seeded
	add := func(title, body, stage string) error {
		word, ok := confStates[stage]
		if !ok {
			return fmt.Errorf("the stage %q has no state word", stage)
		}
		n := len(seeded.Keys) + 1
		is := fakegithub.Issue{
			Number: n, NodeID: "NODE_" + strconv.Itoa(n), Title: title, State: "open",
			HTMLURL: fmt.Sprintf("%s/acme/shop/issues/%d", f.URL(), n),
		}
		if body != "" {
			is.Body = &body
		}
		switch {
		case strings.HasPrefix(word, "closed:"):
			is.State, is.StateReason = "closed", strings.TrimPrefix(word, "closed:")
		case word != "open":
			is.Labels = []string{word}
		}
		f.AddIssue("acme", "shop", is)
		seeded.Keys = append(seeded.Keys, fmt.Sprintf("acme/shop#%d", n))
		seeded.States = append(seeded.States, word)
		return nil
	}
	for _, it := range req.Items {
		if err := add(it.Title, it.Body, string(it.Stage)); err != nil {
			return trackertest.Seeded{}, err
		}
	}
	if req.ManyPages && len(req.Items) > 0 {
		for i := range 120 {
			if err := add(fmt.Sprintf("page filler %d", i+1), "", string(req.Items[0].Stage)); err != nil {
				return trackertest.Seeded{}, err
			}
		}
	}
	seeded.Missing = "acme/shop#9999"
	seeded.Target = &gungnir.TrackerTarget{Scope: "acme/shop", URL: f.URL()}
	seeded.Token = confToken
	return seeded, nil
}

func (s *confSetup) Inspect(_ context.Context, key string) (trackertest.Inspection, error) {
	f, err := s.last()
	if err != nil {
		return trackertest.Inspection{}, err
	}
	_, num, _ := strings.Cut(key, "#")
	n, err := strconv.Atoi(num)
	if err != nil || key != "acme/shop#"+num {
		return trackertest.Inspection{}, fmt.Errorf("%q is not a key", key)
	}
	is, ok := f.Issue("acme", "shop", n)
	if !ok {
		return trackertest.Inspection{}, fmt.Errorf("%s is not in the fake", key)
	}
	wire := wireIssue{State: is.State, StateReason: is.StateReason}
	for _, l := range is.Labels {
		wire.Labels = append(wire.Labels, struct {
			Name string `json:"name"`
		}{l})
	}
	state, err := stateOf(wire, confMapped)
	if err != nil {
		return trackertest.Inspection{}, err
	}
	in := trackertest.Inspection{State: state, Title: is.Title}
	if is.Body != nil {
		in.Body = stripMarker(*is.Body)
	}
	for _, c := range f.Comments("acme", "shop", n) {
		if commentMarkerLine.MatchString(lastLine(c)) {
			c = strings.TrimSuffix(strings.TrimSuffix(c, lastLine(c)), "\n")
			c = strings.TrimSuffix(c, "\n")
		}
		in.Comments = append(in.Comments, c)
	}
	return in, nil
}

func (s *confSetup) Fault(_ context.Context, kind trackertest.FaultKind) (trackertest.FaultPlan, error) {
	if kind == trackertest.FaultTransitionRefused {
		return trackertest.FaultPlan{}, trackertest.ErrUnsupported
	}
	if kind == trackertest.FaultUnreachable {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return trackertest.FaultPlan{}, err
		}
		addr := l.Addr().String()
		if err := l.Close(); err != nil {
			return trackertest.FaultPlan{}, err
		}
		return trackertest.FaultPlan{Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: "http://" + addr}}, nil
	}
	f, err := s.last()
	if err != nil {
		return trackertest.FaultPlan{}, err
	}
	switch kind {
	case trackertest.FaultRateLimited:
		f.SetRateLimited(true)
	case trackertest.FaultCredentialRefused:
		return trackertest.FaultPlan{Token: confWrong}, nil
	case trackertest.FaultWriteRefused:
		f.SetWriteRefused(true)
	default:
		return trackertest.FaultPlan{}, trackertest.ErrUnsupported
	}
	return trackertest.FaultPlan{}, nil
}

func (s *confSetup) Label(_ context.Context, key, word string) error {
	f, err := s.last()
	if err != nil {
		return err
	}
	f.Label(key, word)
	return nil
}

func (s *confSetup) Cleanup(context.Context) error {
	for _, f := range s.fakes {
		f.Close()
	}
	s.fakes = nil
	return nil
}

func TestConformance(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bifrost-github")
	out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "./cmd/bifrost-github").CombinedOutput() //nolint:gosec // fixed arguments
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	rep := trackertest.Run(t, trackertest.Config{Program: bin, Env: []string{}, Setup: &confSetup{}})
	if failed := rep.Failed(); len(failed) > 0 {
		t.Fatalf("failed cases: %+v", failed)
	}
	status := func(name string) (trackertest.Status, bool) {
		for _, c := range rep.Cases {
			if strings.Contains(c.Name, name) {
				return c.Status, true
			}
		}
		return "", false
	}
	if st, ok := status("unmapped-label"); !ok || st != trackertest.Passed {
		t.Errorf("unmapped-label: %q (found %v), want passed", st, ok)
	}
	if st, ok := status("transition_refused"); !ok || st != trackertest.Skipped {
		t.Errorf("errors/transition_refused: %q (found %v), want skipped", st, ok)
	}
}
