package main

// `aimem docs` — shared documents over the hub (docs/DESIGN-shared-docs.md).
// Named `docs` (plural) because `aimem doc` is the design-document
// synthesizer and hub timers already call it; recorded as a proposal
// correction. The hub is the authority; the local file is the working
// copy; the checkpoint path publishes changed bound files automatically,
// so push/pull here are for deliberate moments — resolving a conflict,
// bringing a fresh clone current, retiring a doc.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"aimem/internal/adapter"
	"aimem/internal/confine"
	"aimem/internal/diff3"
	"aimem/internal/ident"
	"aimem/internal/store"
)

// docsUsage is the usage text of `aimem docs`.
const docsUsage = `usage: aimem docs <list|sync|push|pull|diff|merge|log|rm> [name] [--force]
       aimem docs push --all
       aimem docs log <name> [-n N]

Shared documents: whole files (the handoff, runbooks) versioned on the
project's hub with compare-and-swap. Bound files (docs/SESSION-STATE.md
by default, plus .aimem.json "docs" entries) publish automatically on
every checkpoint; these commands are for deliberate moments. "sync"
runs the periodic reconcile (pull / clean-merge / push) right now. A
bound file git tracks moves automatically only on the documents branch
(.aimem.json "docs_branch", else origin/HEAD's); push and pull move it
by hand on any branch.`

func docsCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(docsUsage)
	}
	sub, rest := args[0], args[1:]
	force, all := false, false
	var names []string
	for _, a := range rest {
		if a == "--force" || a == "-f" {
			force = true
		} else if a == "--all" {
			all = true
		} else {
			names = append(names, a)
		}
	}

	// Bound files are relative to the directory whose .aimem.json governs
	// this one: the checkout root, or a linked worktree's main checkout.
	dir := ident.ProjectDir(".")
	projID, err := ident.ProjectID(dir)
	if err != nil {
		return err
	}
	hubName, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return err // a binding that does not parse, or names an invalid hub, never routes to the default hub
	}
	// hubSel is the hub chosen here, by name ("" names the default): the
	// bulk forms pass it on, so the documents go to it or nowhere.
	hubSel, hub := adapter.ResolveHub(stateRoot(), hubName)
	if hub == nil && hubName != "" {
		return fmt.Errorf("this checkout binds hub %q, which is not configured on this machine (aimem hub add %s <url> <token>)", hubName, hubName)
	}
	if hub == nil {
		return fmt.Errorf("no hub configured (aimem hub add ...) — shared docs live on the hub")
	}
	docsHubChosen(dir)
	c := adapter.NewClient(stateRoot())
	host, _ := os.Hostname()
	by := adapter.Writer(host, "cli", dir, "")

	one := func() (string, error) {
		if len(names) != 1 {
			return "", fmt.Errorf("usage: aimem docs %s <name>", sub)
		}
		return names[0], nil
	}
	boundPath := func(name string) string {
		bound, _ := docsBindings(dir)
		return bound[name]
	}
	// removed is the answer for a bound document whose file is gone.
	removed := func(rel, name string) error {
		return fmt.Errorf("%s is not in this checkout: `aimem docs pull %s` restores it, `aimem docs rm %s --force` retires it on the hub for every machine", rel, name, name)
	}

	switch sub {
	case "sync":
		// The doc-collab reconcile (DESIGN-doc-collab), on demand instead
		// of waiting for the periodic sync: fast-forward pulls, clean
		// merges, conflict previews — each action prints as it happens —
		// then publish whatever is locally changed.
		if ident.DocsAutoOff(dir) {
			fmt.Println(`automatic sync is off in this checkout ("docs_auto": false in .aimem.json): nothing was pulled or published; ` +
				"`aimem docs pull <name>` and `aimem docs push <name>` move a document by hand")
			return nil
		}
		// Run by a person, it reports every document it holds back, in
		// either direction, on every run (the owner's decision of
		// 2026-12-14); "said once" binds the automatic writers only.
		held := c.ReconcileDocsByHand(hub, projID, dir)
		res := c.PublishDocsAuto(dir, projID, hubSel, by)
		for _, line := range append(c.GateLines(), held...) {
			fmt.Fprintln(os.Stderr, line)
		}
		if len(res) == 0 && len(held) == 0 {
			if err := hubGone(hubSel); err != nil {
				return err
			}
			fmt.Println("docs in sync (nothing to publish)")
		}
		return printPushResults(projID, res)

	case "list", "ls":
		docs, err := c.ListHubDocs(hub, projID)
		if err != nil {
			return err
		}
		if line := otherSyncHubLine(c, projID, dir); line != "" {
			fmt.Println(line)
		}
		bound, order := docsBindings(dir)
		if len(docs) == 0 && len(order) == 0 {
			fmt.Println("no shared documents yet — bound files publish on the next checkpoint, or: aimem docs push <name>")
			return nil
		}
		onHub := map[string]bool{}
		for _, d := range docs {
			onHub[d.Name] = true
			state := "hub-only"
			if rel, ok := bound[d.Name]; ok {
				state = rel + docsLocalState(c, projID, dir, d.Name, rel)
			}
			mark := ""
			if d.Deleted {
				mark = " [deleted]"
			}
			fmt.Printf("%-24s rev %-4d %s  by %-24s %s%s\n", d.Name, d.Rev, d.UpdatedAt, d.UpdatedBy, state, mark)
		}
		for _, name := range order {
			if !onHub[name] {
				rel := bound[name]
				fmt.Printf("%-24s %-8s %s%s (not on the hub)\n", name, "-", rel, docsLocalState(c, projID, dir, name, rel))
			}
		}
		return nil

	case "push":
		if len(names) == 0 {
			if !all {
				// Without names it says what it would push and pushes
				// nothing; only a name or --all publishes.
				pending := docsPending(c, projID, dir)
				if len(pending) == 0 {
					fmt.Println("nothing to publish (all bound docs unchanged)")
				}
				for _, p := range pending {
					fmt.Println(p)
				}
				return &exitCodeError{2, errors.New("nothing pushed: name the documents to push, or push all of them with `aimem docs push --all`")}
			}
			res := c.PublishDocs(dir, projID, hubSel, by)
			if len(res) == 0 {
				if err := hubGone(hubSel); err != nil {
					return err
				}
				fmt.Println("nothing to publish (all bound docs unchanged)")
			}
			return printPushResults(projID, res)
		}
		if all {
			return errors.New("usage: aimem docs push [--all | <name>] [--force]")
		}
		name, err := one()
		if err != nil {
			return err
		}
		rel := boundPath(name)
		if rel == "" {
			return fmt.Errorf("%q is not a bound file (docs/SESSION-STATE.md is bound by default; add others to .aimem.json \"docs\")", name)
		}
		body, err := confine.ReadFile(dir, filepath.Join(dir, filepath.FromSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			return removed(rel, name)
		}
		if err != nil {
			return err
		}
		if len(body) > store.WarnDocBytes {
			fmt.Fprintf(os.Stderr, "aimem: %s is %d KB, over the %d KB a shared document should stay under (the hub refuses over %d KB)\n",
				name, len(body)/1024, store.WarnDocBytes/1024, store.MaxDocBytes/1024)
		}
		if other := c.DocNestedBinding(dir, projID, name); other != "" && !force {
			return fmt.Errorf("%s here and the binding in %s both publish document %s of project %s; remove one binding, or publish this one with --force", rel, other, name, projID)
		}
		st := c.DocSyncAt(projID, dir, name, hub)
		if line := adapter.FirstMarkerLine(body); st.Markers && line != "" && !force {
			return &adapter.MarkersError{Rel: rel, Name: name, Line: line}
		}
		baseRev := st.Rev
		if force {
			if cur, err := c.GetHubDoc(hub, projID, name, 0); err == nil {
				baseRev = cur.Rev
			}
		}
		doc, err := c.PutHubDoc(hub, projID, name, string(body), by, baseRev)
		if err != nil {
			var conflict *adapter.DocConflictError
			if errors.As(err, &conflict) && conflict.Doc.Deleted {
				return fmt.Errorf("%s was retired on the hub at rev %d by %s; `aimem docs push %s --force` publishes this file again", name, conflict.Doc.Rev, conflict.Doc.UpdatedBy, name)
			}
			if conflict != nil && !st.Synced() {
				return fmt.Errorf("%s was never synced here: take the hub's with `aimem docs pull %s --force` (this text is saved first), or publish this one over it with `aimem docs push %s --force`", rel, name, name)
			}
			return err
		}
		// Recorded only while the entry is the one read before the hub
		// request, so a merge recorded meanwhile keeps its markers.
		sayRecord(c.DocSyncRecordIf(projID, dir, name, st, doc.Rev, hashHex(body)))
		fmt.Printf("%s -> rev %d\n", name, doc.Rev)
		return nil

	case "pull":
		name, err := one()
		if err != nil {
			return err
		}
		doc, err := c.GetHubDoc(hub, projID, name, 0)
		if err != nil {
			return err
		}
		if doc.Deleted {
			return fmt.Errorf("%s is deleted on the hub (rev %d by %s)", name, doc.Rev, doc.UpdatedBy)
		}
		rel := boundPath(name)
		if rel == "" {
			rel = "docs/" + name + ".md"
		}
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		if err := confine.Check(dir, abs); err != nil {
			return err
		}
		// Never clobber unpublished local work: losing an uncommitted
		// handoff to a pull would be this feature's worst possible bug. A
		// file `docs merge` left with conflict markers holds the only copy
		// of its local side, though its hash is the recorded one.
		cur, rerr := confine.ReadFile(dir, abs)
		if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return rerr
		}
		st := c.DocSyncAt(projID, dir, name, hub)
		if st.Rev > doc.Rev {
			// An answer that left the hub before this checkout recorded a
			// newer revision (a push meanwhile): installing it would roll
			// the file back.
			return fmt.Errorf("%s not replaced: the hub answered rev %d, older than rev %d this checkout recorded meanwhile; run the pull again (if the hub really holds an older revision now, `aimem docs merge %s` takes it)", rel, doc.Rev, st.Rev, name)
		}
		markers := rerr == nil && st.Markers && adapter.FirstMarkerLine(cur) != ""
		if rerr == nil && (hashHex(cur) != st.Hash || markers) && string(cur) != doc.Body {
			if !force {
				if markers {
					return fmt.Errorf("%s still holds the conflict markers `aimem docs merge %s` wrote, with the only copy of its local side — resolve them and push, or --force to replace it with rev %d (the replaced text is saved first)", rel, name, doc.Rev)
				}
				return fmt.Errorf("%s has local changes not on the hub — `aimem docs diff %s` to compare, --force to overwrite with rev %d (the replaced text is saved first)", rel, name, doc.Rev)
			}
			// The replaced text is saved before the file is replaced, so
			// the choice cannot lose it.
			saved, err := c.DocSaveReplaced(projID, name, cur)
			if err != nil {
				return fmt.Errorf("%s not replaced: saving its text first failed: %w", rel, err)
			}
			fmt.Printf("%s: the replaced text is saved at %s\n", rel, saved)
		}
		if err := c.StillBinds(dir, hub); err != nil {
			return fmt.Errorf("%s not replaced: %w", rel, err)
		}
		if rerr != nil {
			err = confine.CreateFile(dir, abs, []byte(doc.Body), 0o644)
		} else {
			err = adapter.ReplaceIfUnchanged(dir, abs, cur, []byte(doc.Body))
		}
		if err != nil {
			return fmt.Errorf("%s not replaced: %w; run the pull again", rel, err)
		}
		sayRecord(c.DocSyncRecordIf(projID, dir, name, st, doc.Rev, hashHex([]byte(doc.Body))))
		fmt.Printf("%s <- rev %d (%s by %s)\n", rel, doc.Rev, doc.UpdatedAt, doc.UpdatedBy)
		return nil

	case "merge":
		// Three-way merge (FEATURE-PROPOSALS #3): base = the revision this
		// machine last synced (sidecar), fetched from the hub's retained
		// history; local = the bound file; other = the hub's current body.
		// Non-overlapping edits apply silently, overlaps become conflict
		// markers in the file. Local edits can never be lost: they end up
		// merged or inside a marker block.
		name, err := one()
		if err != nil {
			return err
		}
		rel := boundPath(name)
		if rel == "" {
			return fmt.Errorf("%q has no bound local file — merge needs one (read_doc/update_doc is the unbound flow)", name)
		}
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		if err := confine.Check(dir, abs); err != nil {
			return err
		}
		st := c.DocSyncAt(projID, dir, name, hub)
		local, err := confine.ReadFile(dir, abs)
		if errors.Is(err, fs.ErrNotExist) {
			return removed(rel, name)
		}
		if err != nil {
			return fmt.Errorf("no local file to merge (%v) — `aimem docs pull %s` instead", err, name)
		}
		if line := adapter.FirstMarkerLine(local); st.Markers && line != "" {
			return fmt.Errorf("%s still holds the conflict markers the last `aimem docs merge %s` wrote (first: %q): resolve them all, then `aimem docs push %s`", rel, name, line, name)
		}
		cur, err := c.GetHubDoc(hub, projID, name, 0)
		if err != nil {
			return err
		}
		if cur.Deleted {
			return fmt.Errorf("%s is deleted on the hub (rev %d by %s) — nothing to merge with", name, cur.Rev, cur.UpdatedBy)
		}
		if string(local) == cur.Body {
			sayRecord(c.DocSyncRecordIf(projID, dir, name, st, cur.Rev, hashHex(local)))
			fmt.Printf("%s: local file already matches hub rev %d — nothing to merge\n", name, cur.Rev)
			return nil
		}
		baseRev := st.Rev
		if baseRev == cur.Rev {
			return fmt.Errorf("%s: local edits are based on the hub's current rev %d — no divergence; just `aimem docs push %s`", name, cur.Rev, name)
		}
		base := ""
		if baseRev > 0 {
			if bd, err := c.GetHubDoc(hub, projID, name, baseRev); err == nil && !bd.Deleted {
				base = bd.Body
			} else {
				fmt.Fprintf(os.Stderr, "aimem: base rev %d no longer retained on the hub — two-way merge (expect more conflicts)\n", baseRev)
			}
		} else {
			fmt.Fprintf(os.Stderr, "aimem: %s was never synced here, so the merge has no common base: the whole file is one conflict\n", rel)
		}
		merged, conflicts, err := diff3.MergeText(base, string(local),
			cur.Body, "local ("+rel+")", fmt.Sprintf("hub rev %d by %s", cur.Rev, cur.UpdatedBy))
		if err != nil {
			return err
		}
		if err := c.StillBinds(dir, hub); err != nil {
			return fmt.Errorf("%s not merged: %w", rel, err)
		}
		if conflicts > 0 {
			// The flag that withholds the file from every hub is durable
			// before the markers are in the file.
			if err := c.DocSyncMarkFile(projID, dir, name); err != nil {
				return fmt.Errorf("%s not merged: its record could not be written (%w); the file is left as it was", rel, err)
			}
		}
		if err := adapter.ReplaceIfUnchanged(dir, abs, local, []byte(merged)); err != nil {
			return fmt.Errorf("%s not merged: %w; run the merge again", rel, err)
		}
		// A preview an older version left in the checkout is settled; any
		// other file of that name is the person's.
		adapter.DropLegacyPreview(dir, abs)
		if conflicts == 0 && merged == cur.Body {
			sayRecord(c.DocSyncRecordIf(projID, dir, name, st, cur.Rev, hashHex([]byte(cur.Body))))
			fmt.Printf("%s: no local changes since rev %d; %s now holds hub rev %d\n", name, baseRev, rel, cur.Rev)
			return nil
		}
		if conflicts == 0 {
			// Rebase the sidecar onto the hub's current rev, with the HUB
			// body's hash: the merged file then reads as a pending local
			// change, so the next checkpoint auto-publishes it (or push
			// now). CAS is satisfied either way.
			sayRecord(c.DocSyncRecordIf(projID, dir, name, st, cur.Rev, hashHex([]byte(cur.Body))))
			fmt.Printf("%s: merged cleanly into %s — review it; the next checkpoint publishes it (or `aimem docs push %s` now)\n",
				name, rel, name)
			return nil
		}
		// Conflicted: record the WRITTEN file's hash, so the auto-publisher
		// stays quiet until a human resolves the markers (any edit changes
		// the hash and the resolved file then pushes against the current
		// rev). Conflict markers must never reach the hub on their own. It
		// is recorded whatever another writer recorded meanwhile: the flag
		// only withholds the file, so it can lose nothing.
		err = c.DocSyncRecordMarkers(projID, dir, name, st, cur.Rev, hashHex([]byte(merged)))
		if err != nil && !errors.As(err, new(*adapter.HubChangedError)) {
			return fmt.Errorf("%d conflict(s) written to %s, which stays withheld from every hub, but its record could not be written: %w", conflicts, rel, err)
		}
		sayRecord(err)
		fmt.Printf("%s: %d conflict(s) written to %s — resolve the <<<<<<< blocks, then `aimem docs push %s` (auto-publish waits for your edit)\n",
			name, conflicts, rel, name)
		return nil

	case "diff":
		name, err := one()
		if err != nil {
			return err
		}
		doc, err := c.GetHubDoc(hub, projID, name, 0)
		if err != nil {
			return err
		}
		rel := boundPath(name)
		if rel == "" {
			return fmt.Errorf("%q has no bound local file to diff against", name)
		}
		local, err := confine.ReadFile(dir, filepath.Join(dir, filepath.FromSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			return removed(rel, name)
		}
		if err != nil {
			return err
		}
		if string(local) == doc.Body {
			fmt.Printf("%s: local file matches hub rev %d\n", name, doc.Rev)
			return nil
		}
		fmt.Printf("--- hub %s rev %d (%s by %s)\n+++ local %s\n", name, doc.Rev, doc.UpdatedAt, doc.UpdatedBy, rel)
		printUnifiedish(doc.Body, string(local))
		return nil

	case "log":
		// -n N shows the N newest of the revisions the hub kept; without
		// it (or with --all) every kept revision is shown.
		limit := 0
		var rest []string
		for i := 0; i < len(names); i++ {
			if names[i] != "-n" {
				rest = append(rest, names[i])
				continue
			}
			if i+1 == len(names) {
				return errors.New("usage: aimem docs log <name> [-n N | --all]")
			}
			n, err := strconv.Atoi(names[i+1])
			if err != nil || n < 1 {
				return fmt.Errorf("-n takes a count of 1 or more, not %q", names[i+1])
			}
			limit, i = n, i+1
		}
		if all {
			limit = 0
		}
		names = rest
		name, err := one()
		if err != nil {
			return err
		}
		var res struct {
			Revisions []adapter.HubDoc `json:"revisions"`
		}
		if err := c.HubDocGetJSON(hub, projID, name, "/log", &res); err != nil {
			return err
		}
		if limit > 0 && len(res.Revisions) > limit {
			res.Revisions = res.Revisions[:limit]
		}
		for _, d := range res.Revisions {
			mark := ""
			if d.Deleted {
				mark = "  [deleted]"
			}
			fmt.Printf("rev %-4d %s  by %s%s\n", d.Rev, d.UpdatedAt, d.UpdatedBy, mark)
		}
		return nil

	case "rm":
		name, err := one()
		if err != nil {
			return err
		}
		cur, err := c.GetHubDoc(hub, projID, name, 0)
		if err != nil {
			return err
		}
		if cur.Deleted {
			sayRecord(c.DocSyncForget(projID, dir, name, hub))
			fmt.Printf("%s is already retired on the hub (rev %d by %s); nothing to do\n", name, cur.Rev, cur.UpdatedBy)
			return nil
		}
		if !force {
			return fmt.Errorf("retire %s (rev %d, %d bytes)? re-run with --force — this tombstones the doc for every machine", name, cur.Rev, len(cur.Body))
		}
		if err := c.DeleteHubDoc(hub, projID, name, by, cur.Rev); err != nil {
			return err
		}
		sayRecord(c.DocSyncForget(projID, dir, name, hub))
		fmt.Printf("%s retired (tombstone at rev %d)\n", name, cur.Rev+1)
		return nil
	}
	return fmt.Errorf("unknown subcommand %q\n%s", sub, docsUsage)
}

// hubGone is the bulk forms' check of an empty result: when the hub they
// chose is no longer configured on this machine, nothing was published
// there, which is a failure and not "unchanged".
func hubGone(hubSel string) error {
	if _, h := adapter.ResolveHub(stateRoot(), hubSel); h == nil {
		return fmt.Errorf("hub %q is no longer configured on this machine (aimem hub add %s <url> <token>); nothing was published", hubSel, hubSel)
	}
	return nil
}

// docsHubChosen runs right after a docs command chose its hub; a test sets
// it to change the binding at that moment.
var docsHubChosen = func(dir string) {}

// sayRecord tells the person when the command's result was not recorded:
// the checkout's binding moved to another hub while it ran, or the record
// could not be written. A record another writer changed meanwhile is that
// writer's, and says nothing.
func sayRecord(err error) {
	switch {
	case err == nil || errors.Is(err, adapter.ErrRecordChanged):
	case errors.As(err, new(*adapter.HubChangedError)):
		fmt.Fprintf(os.Stderr, "aimem: %v\n", err)
	default:
		fmt.Fprintf(os.Stderr, "aimem: this checkout's record of the document could not be written (%v); the next checkpoint or sync finds the hub's revision again\n", err)
	}
}

// printPushResults prints each document's outcome and fails when any
// document was not published.
func printPushResults(projID string, res []adapter.DocPushResult) error {
	failed := 0
	for _, r := range res {
		if errors.As(r.Err, new(*adapter.DocGateError)) || errors.As(r.Err, new(*adapter.RepeatError)) {
			// Left alone by rule, not failed: said, and not counted.
			fmt.Fprintln(os.Stderr, adapter.DocNotPublished(projID, r))
		} else if r.Err != nil {
			failed++
			fmt.Fprintln(os.Stderr, adapter.DocNotPublished(projID, r))
		} else {
			fmt.Printf("%s -> rev %d\n", r.Name, r.Rev)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d document(s) not published", failed, len(res))
	}
	return nil
}

// docsBindings is every document the checkout dir binds, by name, with the
// names in binding order: the bound files, and the default handoff also
// when its file is gone, since a removed handoff is still bound.
func docsBindings(dir string) (map[string]string, []string) {
	bound := map[string]string{}
	var order []string
	add := func(rel string) {
		name := ident.DocName(rel)
		if _, ok := bound[name]; !ok {
			bound[name] = rel
			order = append(order, name)
		}
	}
	for _, rel := range ident.ProjectDocs(dir) {
		add(rel)
	}
	if ident.HandoffBound(dir) {
		add(ident.DefaultDocPath)
	}
	return bound, order
}

// docsBindingLine says why a checkout's shared documents go to no hub: its
// .aimem.json cannot be read, or names a hub this machine has not
// configured. "" when the binding names a configured hub (or the default).
func docsBindingLine(dir string) string {
	name, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return fmt.Sprintf("aimem: the hub binding in %s cannot be read (%v), so this checkout's shared documents go to no hub until the file is fixed.",
			filepath.Join(dir, ".aimem.json"), err)
	}
	if name == "" {
		return ""
	}
	if _, h := adapter.ResolveHub(stateRoot(), name); h == nil {
		return fmt.Sprintf("aimem: this checkout binds hub %q, which is not configured on this machine, so its shared documents go to no hub until `aimem hub add %s <url> <token>` runs.", name, name)
	}
	return ""
}

// otherSyncHubLine says, for a checkout bound to another hub than the one
// this machine's sync reconciles the project with, that the sync does not
// reconcile this checkout's documents; "" otherwise.
func otherSyncHubLine(c *adapter.Client, projID, dir string) string {
	synced, bound := c.DocOtherSyncHub(projID, dir)
	if synced == "" {
		return ""
	}
	return fmt.Sprintf("aimem: this checkout binds hub %q, but this machine's sync reconciles project %s with hub %q (a machine keeps one hub per project), "+
		"so the sync does not reconcile this checkout's shared documents; its checkpoints still publish them to %q, and `aimem docs sync` here reconciles them with it.",
		bound, projID, synced, bound)
}

// docsLocalState is the list's note on a bound document's local file,
// from the record alone (no hub request).
func docsLocalState(c *adapter.Client, projID, dir, name, rel string) string {
	st := c.DocSyncOf(projID, dir, name)
	body, err := confine.ReadFile(dir, filepath.Join(dir, filepath.FromSlash(rel)))
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf(" (cannot be read: %v)", err)
	case err != nil && st.Synced():
		return " (removed here)"
	case err != nil:
		return " (no local file)"
	case st.Markers && adapter.FirstMarkerLine(body) != "":
		return " (conflict markers unresolved)"
	case st.Own:
		return " (own copy, never synced)"
	case !st.Synced():
		return " (never synced here)"
	case st.Hash != hashHex(body):
		return " (local differs)"
	}
	return ""
}

// docsPending lists the bound documents whose text differs from what this
// checkout last synced, each with the revision a push would base on.
func docsPending(c *adapter.Client, projID, dir string) []string {
	var out []string
	for _, rel := range ident.ProjectDocs(dir) {
		name := ident.DocName(rel)
		body, err := confine.ReadFile(dir, filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			out = append(out, fmt.Sprintf("%-24s %s: cannot be read (%v)", name, rel, err))
			continue
		}
		if err != nil {
			continue
		}
		st := c.DocSyncOf(projID, dir, name)
		switch {
		case st.Markers && adapter.FirstMarkerLine(body) != "":
			out = append(out, fmt.Sprintf("%-24s %s: conflict markers unresolved (resolve them, then push it)", name, rel))
		case st.Own:
			out = append(out, fmt.Sprintf("%-24s %s: own copy, never synced (publishing it needs --force)", name, rel))
		case !st.Synced():
			out = append(out, fmt.Sprintf("%-24s %s: never synced here", name, rel))
		case st.Hash != hashHex(body):
			out = append(out, fmt.Sprintf("%-24s %s: changed since rev %d", name, rel, st.Rev))
		}
	}
	return out
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// printUnifiedish prints a minimal line diff — enough to see what
// diverged without shipping a diff library for two small text files.
func printUnifiedish(hubBody, local string) {
	h, l := strings.Split(hubBody, "\n"), strings.Split(local, "\n")
	seen := map[string]bool{}
	for _, line := range h {
		seen[line] = true
	}
	inLocal := map[string]bool{}
	for _, line := range l {
		inLocal[line] = true
	}
	for _, line := range h {
		if !inLocal[line] {
			fmt.Println("-" + line)
		}
	}
	for _, line := range l {
		if !seen[line] {
			fmt.Println("+" + line)
		}
	}
}

var _ = flag.ErrHelp
