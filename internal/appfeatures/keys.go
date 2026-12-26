// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/webui"
)

// keyPlan is what a new key would mean.
type keyPlan struct {
	Algorithm   string `json:"algorithm"`
	PostQuantum bool   `json:"post_quantum"`
	// Direct and Reverse servers get the new key. Own ones have a key of their
	// own, which stays.
	Direct  []string `json:"direct"`
	Reverse []string `json:"reverse"`
	Own     []string `json:"own"`
	// Offline are those that did not answer lately. One that is away stops the
	// change, unless those are left out.
	Offline []string `json:"offline"`
	// OnOldKey were left out the last time.
	OnOldKey []string `json:"on_old_key"`
	// Interrupted: the last change did not end, and has to first.
	Interrupted bool `json:"interrupted"`
	// Moving: the move to the post-quantum key is under way, and CanMove that it
	// is possible.
	Moving  bool `json:"moving"`
	CanMove bool `json:"can_move"`
	// Blockers are why no new key can be made now.
	Blockers []string `json:"blockers"`
}

func planKeys(r *appapi.Registrar) (keyPlan, error) {
	plan, err := r.App().PlanKeyRotation()
	if err != nil {
		return keyPlan{}, err
	}
	cfg, err := core.LoadConfigShared(core.ConfigPath(r.App().ConfigDir))
	if err != nil {
		return keyPlan{}, err
	}
	out := keyPlan{Algorithm: plan.Algorithm, PostQuantum: cfg.Crypto.PostQuantumKey(), Direct: orEmpty(plan.Direct), Reverse: orEmpty(plan.Reverse), Own: orEmpty(plan.Skipped), OnOldKey: orEmpty(plan.OnRetiredKey),
		Offline: []string{}, Interrupted: plan.Interrupted, Moving: core.KeyMigrationInProgress(cfg.Crypto), Blockers: []string{}}
	out.CanMove = out.Moving || !out.PostQuantum && fleetcrypto.PostQuantumSignaturesAvailable()
	for _, blocker := range plan.Blockers {
		out.Blockers = append(out.Blockers, r.Redact(blocker))
	}
	servers, err := r.App().ListServers()
	if err != nil {
		return keyPlan{}, err
	}
	for _, s := range servers {
		if !slices.Contains(out.Own, s.Name) && webui.ServerStatus(s) == "offline" {
			out.Offline = append(out.Offline, s.Name)
		}
	}
	return out, nil
}

func keysFeature() appapi.Extension {
	var work *appapi.Stages
	return appapi.Extension{
		Feature: "keys",
		Register: func(r *appapi.Registrar) error {
			dir := r.App().ConfigDir
			work = r.NewStages(func() { r.Notify("keys", "now", "glance") })
			r.Watch("keys", core.ConfigPath(dir), core.KeysPath(dir), core.KeyRotationSkippedPath(dir))
			r.WatchNames("keys", core.ServersPath(dir))
			r.ShowNow(func() []appapi.NowItem { return work.Now("Changing fleet's key") })
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				keys, servers, err := r.App().ControllerKeys()
				if err != nil {
					r.Failed(w, err)
					return
				}
				appapi.WriteJSON(w, map[string]any{"keys": keys, "servers": servers})
			})
			r.Handle(http.MethodGet, "/plan", func(w http.ResponseWriter, _ *http.Request) {
				plan, err := planKeys(r)
				if err != nil {
					r.Failed(w, err)
					return
				}
				appapi.WriteJSON(w, plan)
			})
			r.Handle(http.MethodGet, "/rotate", work.Get)
			r.Handle(http.MethodGet, "/stream", work.Stream)
			r.Handle(http.MethodPost, "/rotate", func(w http.ResponseWriter, req *http.Request) { rotateKeys(r, work, w, req) })
			r.Handle(http.MethodPost, "/move", func(w http.ResponseWriter, req *http.Request) { moveKeys(r, work, w, req) })
			return nil
		},
		Busy: func() int { return work.Running() },
		Close: func() {
			if work != nil {
				work.Wait()
			}
		},
	}
}

const keysBusy = "fleet's key is being changed right now"

func count(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// rotateKeys makes a new key of the same kind and gives it to all servers.
func rotateKeys(r *appapi.Registrar, work *appapi.Stages, w http.ResponseWriter, req *http.Request) {
	var body struct {
		// SkipUnreachable leaves servers out that are away.
		SkipUnreachable bool `json:"skip_unreachable"`
		Confirmed       bool `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	plan, err := planKeys(r)
	if err != nil {
		r.Failed(w, err)
		return
	}
	if len(plan.Blockers) > 0 && !plan.Interrupted {
		conflict(w, "The key cannot be changed now", strings.Join(plan.Blockers, "\n"))
		return
	}
	if !body.Confirmed {
		conditions := []webui.Condition{{Label: "Get the new key", Value: count(len(plan.Direct)+len(plan.Reverse), "server")}}
		if len(plan.Own) > 0 {
			conditions = append(conditions, webui.Condition{Label: "Keep a key of their own", Value: strings.Join(plan.Own, ", ")})
		}
		if len(plan.Offline) > 0 {
			label := "Away, which stops the change"
			if body.SkipUnreachable {
				label = "Away, so they go on trusting the old key until they are back"
			}
			conditions = append(conditions, webui.Condition{Label: label, Value: strings.Join(plan.Offline, ", ")})
		}
		if plan.Interrupted {
			conditions = append(conditions, webui.Condition{Label: "First", Value: "The last change, which did not end, is finished or taken back"})
		}
		appapi.WriteQuestion(w, "Every server gets a new key of fleet, and the one from before stops working", conditions)
		return
	}
	work.Start(w, "key", keysBusy, func(ctx context.Context, s appapi.Stage) (*webui.AppError, string) {
		app, err := r.View()
		if err != nil {
			return &webui.AppError{Code: "internal", Message: err.Error()}, ""
		}
		defer app.Close()
		result, err := app.RotateKeysWithOptions(ctx, core.KeyRotationOptions{SkipUnreachable: body.SkipUnreachable, Progress: showRotation(s)})
		return rotationEnd(r, result, err)
	})
}

// showRotation turns the steps of a rotation into stages.
func showRotation(s appapi.Stage) func(step core.KeyRotationStep, done, total int) {
	words := map[core.KeyRotationStep]string{
		core.RotationChecks: "Looking whether all servers answer", core.RotationSpreads: "Giving the servers the new key", core.RotationProves: "Signing in with the new key",
		core.RotationSwitches: "Changing to the new key", core.RotationCleans: "Taking the old key off the servers", core.RotationGoesBack: "Going back to the key from before",
	}
	var now core.KeyRotationStep
	return func(step core.KeyRotationStep, done, total int) {
		if step == core.RotationProves && total == 0 {
			return // servers that connect to fleet do so at the end
		}
		if step != now {
			now = step
			s.Begin("", string(step), words[step])
		}
		if total > 0 {
			s.Count(done, total)
		}
	}
}

// rotationEnd is what the user is told in the end; nil when all is well.
func rotationEnd(r *appapi.Registrar, result core.KeyRotationResult, err error) (*webui.AppError, string) {
	var failed *core.KeyRotationError
	switch {
	case errors.Is(err, core.ErrKeyRotationBusy):
		return &webui.AppError{Code: "conflict", Message: "Another fleet process is changing the key right now", Hint: "Try again when it has ended."}, ""
	case errors.As(err, &failed) && failed.KeptNewKey:
		return &webui.AppError{Code: "partial", Message: "The new key is in use, but the change could not be finished on every server", Hint: "Change the key again when they answer, which finishes it."}, tasks.Details(r.Redact(err.Error()))
	case errors.As(err, &failed) && !failed.RolledBack:
		return &webui.AppError{Code: "partial", Message: "Something went wrong, and going back to the old key could not be finished", Hint: "Change the key again when all servers answer, which finishes it."}, tasks.Details(r.Redact(err.Error()))
	case err != nil:
		return &webui.AppError{Code: "failed", Message: "The key was not changed, and fleet uses the one from before", Hint: "Look which server did not take part. It can be left out if it is away."}, tasks.Details(r.Redact(err.Error()))
	case len(result.UnreachableServers) > 0:
		var details []string
		for _, s := range result.UnreachableServers {
			details = append(details, s.Server+": "+s.Error)
		}
		return &webui.AppError{Code: "partial", Message: count(len(result.UnreachableServers), "server") + " did not answer and still trusts the old key", Hint: "Fleet gives them the new one when they are back."},
			tasks.Details(r.Redact(strings.Join(details, "\n")))
	}
	return nil, tasks.Details(r.Redact(strings.Join(result.Warnings, "\n")))
}

// moveKeys changes to the post-quantum kind of key, or goes on with that.
func moveKeys(r *appapi.Registrar, work *appapi.Stages, w http.ResponseWriter, req *http.Request) {
	var body struct {
		Confirmed bool `json:"confirmed"`
	}
	if !appapi.ReadJSON(w, req, &body) {
		return
	}
	plan, err := planKeys(r)
	if err != nil {
		r.Failed(w, err)
		return
	}
	switch {
	case plan.PostQuantum && !plan.Moving:
		conflict(w, "Fleet uses a post-quantum key already", "")
		return
	case !plan.CanMove:
		unsupported(w, "this build of fleet cannot make post-quantum keys")
		return
	case !body.Confirmed:
		appapi.WriteQuestion(w, "Fleet gets a post-quantum key and gives it to every server. The old one goes when all of them have it",
			[]webui.Condition{{Label: "Get the new key", Value: count(len(plan.Direct), "server")}, {Label: "From", Value: plan.Algorithm}, {Label: "To", Value: string(fleetcrypto.AlgorithmMLDSA44Ed25519)}})
		return
	}
	work.Start(w, "key", keysBusy, func(ctx context.Context, s appapi.Stage) (*webui.AppError, string) {
		app, err := r.View()
		if err != nil {
			return &webui.AppError{Code: "internal", Message: err.Error()}, ""
		}
		defer app.Close()
		s.Begin("", string(core.RotationSpreads), "Giving the servers the new key")
		var said lockedText
		result, err := app.MigrateToPostQuantumKeyContext(ctx, &said)
		details := tasks.Details(r.Redact(said.String()))
		switch {
		case errors.Is(err, core.ErrKeyMigrationBusy):
			return &webui.AppError{Code: "conflict", Message: "Another fleet process is changing the key right now", Hint: "Try again when it has ended."}, ""
		case err != nil:
			return &webui.AppError{Code: "failed", Message: "The move to the new key did not get through", Hint: "Servers without the new key go on with the old one. Fleet tries again by itself."}, tasks.Details(r.Redact(err.Error()))
		case !result.Complete:
			left := len(result.PendingAgentUpdate) + len(result.Failed)
			hint := "Fleet goes on by itself when they answer."
			if len(result.PendingAgentUpdate) > 0 {
				hint = "Update the agents of " + strings.Join(result.PendingAgentUpdate, ", ") + " first. Fleet goes on by itself then."
			}
			return &webui.AppError{Code: "partial", Message: count(left, "server") + " could not get the new key yet and works with the old one", Hint: hint}, details
		}
		s.Say("All servers have the new key")
		return nil, details
	})
}

// lockedText collects what is written to it.
type lockedText struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (t *lockedText) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.text.Write(p)
}

func (t *lockedText) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.text.String()
}
