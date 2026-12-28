package daemon

import (
	"context"
	"fmt"
	"path"
	"slices"
	"time"

	"charm-bak/internal/protocol"
)

// sourceRewrite handles source_rewrite: paths left out of a source from
// now on, taken out of the snapshots it already has too. A dry run
// counts the snapshots that would change (startCount when it's to run in
// the background). The real one is a job: restic rewrite --forget
// (exclusive lock, like prune), then each replaced snapshot's note and
// pin move to its replacement, then a prune frees the space. The
// repository stays readable throughout (whileCleaning).
func (c *Core) sourceRewrite(ctx context.Context, p protocol.SourceRewriteParams) (protocol.SourceRewriteResult, error) {
	s, ok, err := c.store.Source(p.ID)
	if err != nil {
		return protocol.SourceRewriteResult{}, err
	}
	if !ok {
		return protocol.SourceRewriteResult{}, perr(protocol.ErrNotFound, "No source with id %s.", p.ID)
	}
	if len(p.Excludes) == 0 {
		return protocol.SourceRewriteResult{}, perr(protocol.ErrBadRequest, "Nothing to remove.")
	}
	for _, e := range p.Excludes {
		if !path.IsAbs(e) {
			return protocol.SourceRewriteResult{}, perr(protocol.ErrBadRequest, "%q isn't an absolute path.", e)
		}
	}
	if p.DryRun && p.Background {
		job, err := c.startCount(s, p.Excludes)
		if err != nil {
			return protocol.SourceRewriteResult{}, err
		}
		return protocol.SourceRewriteResult{Job: &job}, nil
	}
	if p.DryRun {
		engine, err := c.engine()
		if err != nil {
			return protocol.SourceRewriteResult{}, err
		}
		n, err := engine.Rewrite(ctx, s.Tag(), p.Excludes, true)
		if err != nil {
			return protocol.SourceRewriteResult{}, err
		}
		return protocol.SourceRewriteResult{Snapshots: n}, nil
	}
	engine, err := c.engine()
	if err != nil {
		return protocol.SourceRewriteResult{}, err
	}
	id, tag, excludes := s.ID, s.Tag(), p.Excludes
	logf("source %s (%s): removing %v from its snapshots", s.Name, s.ID, excludes)
	spec := protocol.Job{Kind: protocol.KindRewrite, Source: &id, Excludes: excludes, Step: protocol.StepRewrite, About: c.lastCountAbout(id, excludes)}
	job := c.enqueueJob(spec, nil, func(ctx context.Context, job protocol.Job) outcome {
		n, rerr := engine.Rewrite(ctx, tag, excludes, false)
		// Lists read while it ran name snapshots that are gone now; one
		// used from here on could put a note or pin on a replaced ID.
		c.mu.Lock()
		c.dropSnapshotListsLocked()
		c.mu.Unlock()
		// Notes and pins follow whatever was rewritten, even when the
		// rewrite failed or was cancelled part-way: restic replaces
		// snapshots one at a time, and a pin left on a replaced ID would
		// let the next retention pass forget the pinned snapshot. So this
		// runs on its own clock, not the cancelled job's.
		mctx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		snaps, err := c.moveRewritten(mctx, engine, tag)
		done()
		// Keep reasons were worked out for the replaced IDs.
		c.mu.Lock()
		delete(c.keepCache, tag)
		c.mu.Unlock()
		if rerr != nil {
			if err != nil {
				logf("source %s: after a rewrite that didn't finish, couldn't move notes and pins: %v", id, err)
			}
			return result(rerr)
		}
		if err != nil {
			return result(fmt.Errorf("rewrote %d snapshots, but couldn't list them to move notes and pins: %w", n, err))
		}
		logf("source %s: rewrote %d snapshots; pruning", id, n)
		freeing := c.now()
		c.rewriteFreeing(job.ID)
		if err := engine.Maintain(ctx); err != nil {
			return result(err)
		}
		c.recalcAdded(ctx, engine, tag, snaps)
		if n > 0 {
			if err := c.store.SetSetting(settingFreeing, seconds(c.now().Sub(freeing))); err != nil {
				logf("saving how long freeing the space took: %v", err)
			}
		}
		return result(nil)
	})
	return protocol.SourceRewriteResult{Job: &job}, nil
}

// settingFreeing is how many seconds the last rewrite took once its
// snapshots were replaced (the prune, mostly): the estimate for the next.
// Before the first there's freeingGuess, what 114 GB on S3 took.
const (
	settingFreeing = "rewrite_freeing_seconds"
	freeingGuess   = 180
)

// countFresh is how long a count's estimate stands for the rewrite that
// follows it.
const countFresh = 24 * time.Hour

// seconds is d in whole seconds, at least 1.
func seconds(d time.Duration) int64 { return max(int64(d.Round(time.Second)/time.Second), 1) }

// freeingAbout is how many seconds a rewrite's last step is expected to
// take on this host.
func (c *Core) freeingAbout() int64 {
	secs := int64(freeingGuess)
	c.store.Setting(settingFreeing, &secs)
	return secs
}

// startCount counts the snapshots of s that have excludes, beside the job
// queue: it only reads, so backups needn't wait for it, nor it for them.
// Its run holds the answer. Asked again while one is running, it's that
// one.
func (c *Core) startCount(s StoredSource, excludes []string) (protocol.Job, error) {
	engine, err := c.engine()
	if err != nil {
		return protocol.Job{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held || c.stopping {
		return protocol.Job{}, perr(protocol.ErrBusy, "The daemon is restarting; try again in a moment.")
	}
	for _, p := range c.counts {
		if *p.job.Source == s.ID && slices.Equal(p.job.Excludes, excludes) {
			return p.job, nil
		}
	}
	id := s.ID
	job := protocol.Job{ID: newJobID(), Kind: protocol.KindCount, Source: &id, Started: c.now(), Excludes: excludes}
	ctx, cancel := context.WithCancel(context.Background())
	if c.counts == nil {
		c.counts = map[string]*pendingJob{}
	}
	c.counts[job.ID] = &pendingJob{job: job, cancel: cancel}
	logf("job %s started: counting the snapshots of %s that have %v", job.ID, s.Name, excludes)
	c.publish(protocol.Event{Name: protocol.EventJobStarted, JobStarted: &protocol.JobStartedEvent{Job: job}})
	go func() {
		defer cancel()
		waitRestic(ctx)
		n, err := engine.Rewrite(ctx, s.Tag(), excludes, true)
		c.finishCount(ctx, job, n, err)
	}()
	return job, nil
}

// finishCount records and announces a count's result.
func (c *Core) finishCount(ctx context.Context, job protocol.Job, n int, err error) {
	o := result(err)
	run := protocol.Run{Job: job.ID, Kind: job.Kind, Source: job.Source, Started: job.Started, Ended: c.now(),
		Status: o.status, Error: o.err, Excludes: job.Excludes}
	if ctx.Err() != nil && err != nil {
		run.Status, run.Error = protocol.RunCancelled, "Cancelled."
	}
	if err == nil && n > 0 {
		// A count reads and re-computes the same folders the rewrite
		// will, so the rewrite takes about as long.
		run.Snapshots, run.About = n, seconds(run.Ended.Sub(run.Started))+c.freeingAbout()
	}
	c.mu.Lock()
	stopping := c.stopping
	c.mu.Unlock()
	if !stopping || run.Status != protocol.RunCancelled {
		if err := c.store.AddRun(run); err != nil {
			logf("job %s: recording the run: %v", job.ID, err)
		}
	}
	logf("job %s %s: %s, took %s, %d snapshots %s", job.ID, run.Status, c.jobWhat(job), run.Ended.Sub(run.Started).Round(time.Second), run.Snapshots, run.Error)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.counts, job.ID)
	c.publish(protocol.Event{Name: protocol.EventJobFinished, JobFinished: &protocol.JobFinishedEvent{Run: run}})
	c.idle.Broadcast()
}

// lastCountAbout is how long the source's last count said removing
// excludes would take; 0 without a recent one for the same paths.
func (c *Core) lastCountAbout(source string, excludes []string) int64 {
	last, err := c.store.LastRun(source, protocol.KindCount)
	if err != nil || last == nil || last.Status != protocol.RunOK || c.now().Sub(last.Ended) > countFresh || !slices.Equal(last.Excludes, excludes) {
		return 0
	}
	return last.About
}

// rewriteFreeing moves the running rewrite to its last step, with the
// time left now that the first step's real length is known.
func (c *Core) rewriteFreeing(id string) {
	about := c.freeingAbout()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == nil || c.current.job.ID != id {
		return
	}
	j := &c.current.job
	j.Step, j.About = protocol.StepPrune, seconds(c.now().Sub(j.Started))+about
	c.publish(protocol.Event{Name: protocol.EventStateChanged, StateChanged: &protocol.StateChangedEvent{State: c.stateLocked(), Job: c.currentJobLocked()}})
}

// moveRewritten carries notes and pins from each replaced snapshot of tag
// to its replacement (restic records the one it replaced as "original").
// Moving one that was moved before does nothing.
func (c *Core) moveRewritten(ctx context.Context, engine Engine, tag string) ([]EngineSnapshot, error) {
	snaps, err := engine.Snapshots(ctx, tag)
	if err != nil {
		return nil, err
	}
	for _, e := range snaps {
		if e.Original != "" {
			if err := c.store.MoveSnapshot(e.Original, e.ID); err != nil {
				logf("moving %s's note and pin to %s: %v", e.Original, e.ID, err)
			}
		}
	}
	return snaps, nil
}

// recalcAdded works out what each rewritten snapshot adds over the one
// before it (restic diff), where that isn't known yet: restic copies the
// original backup's "added" figure into the new snapshot, which counted
// what the rewrite took out. The oldest snapshot adds everything it has.
func (c *Core) recalcAdded(ctx context.Context, engine Engine, tag string, snaps []EngineSnapshot) {
	byTime := slices.Clone(snaps)
	slices.SortFunc(byTime, func(a, b EngineSnapshot) int { return a.Time.Compare(b.Time) })
	done := 0
	for i, e := range byTime {
		if e.Original == "" {
			continue
		}
		if _, ok, err := c.store.Added(e.ID); err != nil || ok {
			continue
		}
		n := e.Bytes
		if i > 0 {
			var err error
			if n, err = engine.Added(ctx, byTime[i-1].ID, e.ID); err != nil {
				logf("recalculating what %s adds: %v", e.ShortID, err)
				return
			}
		}
		if err := c.store.SetAdded(e.ID, n); err != nil {
			return
		}
		done++
	}
	if done > 0 {
		logf("%s: recalculated what %d rewritten snapshots add", tag, done)
	}
}

// recalcAddedLater runs recalcAdded in the background for a source whose
// snapshots include rewritten ones without a figure (rewritten before
// this was built, or by hand), once at a time per source; the source's
// view is republished when it's done, so clients reload its snapshots.
func (c *Core) recalcAddedLater(engine Engine, s StoredSource, snaps []EngineSnapshot) {
	missing := slices.ContainsFunc(snaps, func(e EngineSnapshot) bool {
		if e.Original == "" {
			return false
		}
		_, ok, err := c.store.Added(e.ID)
		return err == nil && !ok
	})
	c.mu.Lock()
	rewriting := c.current != nil && c.current.job.Kind == protocol.KindRewrite
	c.mu.Unlock()
	if !missing || rewriting { // a rewrite works them out itself, once it's through
		return
	}
	if _, busy := c.recalcing.LoadOrStore(s.ID, true); busy {
		return
	}
	go func() {
		defer c.recalcing.Delete(s.ID)
		c.recalcAdded(context.Background(), engine, s.Tag(), snaps)
		c.sourceChanged(s)
	}()
}
