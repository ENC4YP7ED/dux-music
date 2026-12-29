package player

import (
	"context"
	"errors"
	"math"

	"github.com/Conava/dux-music/core/internal/source"
)

// A provider renders one local item. It shares the receiver's transport
// commands, but Dux owns the queue, repeat and end-of-track decisions.
type session struct {
	cancel  context.CancelFunc
	changes chan source.Transport
	ready   bool
}

func (p *Player) providerSession() *session {
	s, _ := p.remote.(*session)
	return s
}

func (s *session) change(v source.Transport) {
	// Only the player loop writes here. Coalesce dragging a slider without
	// losing a pending pause or seek.
	select {
	case old := <-s.changes:
		if v.Volume == nil {
			v.Volume = old.Volume
		}
		if v.Paused == nil {
			v.Paused = old.Paused
		}
		if v.Position == nil {
			v.Position = old.Position
		}
	default:
	}
	s.changes <- v
}

func (s *session) SetPaused(b bool)    { s.change(source.Transport{Paused: &b}) }
func (s *session) Seek(pos float64)    { s.change(source.Transport{Position: &pos}) }
func (s *session) SetVolume(v float64) { s.change(source.Transport{Volume: &v}) }
func (s *session) Stop()               { s.cancel() }

func (p *Player) providerVolume() float64 {
	if p.systemTarget() {
		return 100
	}
	if p.muted {
		return 0
	}
	return min(p.volume, 100)
}

// Pause commands went to the provider while the local engine was idle.
func (p *Player) leaveSession(ctx context.Context) {
	p.remote = nil
	p.castVolume = -1
	if p.proc != nil {
		p.setProp(ctx, "pause", p.paused)
	}
}

func (p *Player) openSession(ctx context.Context, it Item, st Stream, start float64, play bool) {
	p.stop(ctx)
	p.keepStream(it, st)
	run, cancel := context.WithCancel(p.runCtx)
	s := &session{cancel: cancel, changes: make(chan source.Transport, 1)}
	p.remote = s
	p.castVolume = -1
	p.paused = p.paused && !play
	p.noSeek = false
	p.startAt, p.endAt = 0, 0
	p.castSeeking = false
	p.active, p.loaded = true, true
	p.placeAt(start, -1)
	p.dur = st.track(it.Track).Duration
	p.beginPlay(it.UID, start, start)
	p.tellDue(it)
	p.publishQueue()
	p.publishStatus()
	volume := p.providerVolume()
	paused := p.paused
	initial := source.Transport{Paused: &paused, Position: &start, Volume: &volume}
	go func() {
		defer cancel()
		err := st.Playback.Play(run, st.track(it.Track).ID, initial, s.changes, func(v source.Progress) {
			if math.IsNaN(v.Position) || math.IsInf(v.Position, 0) {
				return
			}
			_ = p.do(run, func(context.Context) error {
				if p.remote != s || p.queue.currentUID() != it.UID {
					return nil
				}
				s.ready = true
				p.paused = v.Paused
				p.pos = max(v.Position, 0)
				p.countPlay(p.pos)
				p.lastCall()
				if math.Abs(p.pos-p.lastPos) >= 1 {
					p.publishPosition()
				}
				p.publishStatus()
				return nil
			})
		})
		if run.Err() != nil {
			return
		}
		_ = p.do(run, func(ctx context.Context) error {
			if p.remote != s || p.queue.currentUID() != it.UID {
				return nil
			}
			p.leaveSession(ctx)
			p.loaded = false
			if err != nil {
				if st.Copy != nil {
					p.leaveCopy(ctx, it, st, errors.Is(err, source.ErrNotFound))
					return nil
				}
				p.trackFailed(it, "", err.Error())
				return nil
			}
			p.turn = turnPlayed
			p.endListen(EndPlayed)
			if p.queue.Repeat() == RepeatOne && !p.stopsAtEnd() {
				p.active = false
				return p.loadCurrentOrStop(ctx, true)
			}
			p.moveOn(func() {})
			return nil
		})
	}()
}
