package store

import "github.com/dineshanjana/devpeek/internal/model"

type frameLog struct {
	frames []model.WSFrame
	bytes  int64
	stats  model.WSStats
	seq    uint64
}

func frameSize(f *model.WSFrame) int64 { return int64(96 + len(f.Text) + len(f.Error)) }

// AddFrame records a WebSocket frame for request id. Frames of evicted or
// unknown requests are ignored.
func (s *Store) AddFrame(id uint64, f model.WSFrame) {
	s.mu.Lock()
	if _, ok := s.byID[id]; !ok {
		s.mu.Unlock()
		return
	}
	fl := s.frames[id]
	if fl == nil {
		fl = &frameLog{}
		s.frames[id] = fl
	}
	fl.seq++
	f.Seq = fl.seq
	switch {
	case f.Error != "":
		fl.stats.Errors++
	case f.Direction == "sent":
		fl.stats.Sent++
		fl.stats.BytesSent += int64(f.Size)
	default:
		fl.stats.Received++
		fl.stats.BytesReceived += int64(f.Size)
	}
	fl.stats.LastFrameAt = f.Time
	fl.frames = append(fl.frames, f)
	sz := frameSize(&f)
	fl.bytes += sz
	s.frameBytes += sz
	for len(fl.frames) > s.limits.MaxFramesPerConn {
		s.dropOldestFrameLocked(fl)
	}
	// Over the global budget: trim the connection with the most frames.
	for s.frameBytes > s.limits.MaxFrameBytes {
		var big *frameLog
		for _, l := range s.frames {
			if len(l.frames) > 0 && (big == nil || l.bytes > big.bytes) {
				big = l
			}
		}
		if big == nil {
			break
		}
		s.dropOldestFrameLocked(big)
	}
	s.mu.Unlock()
	cp := f
	s.hub.publish(Event{Kind: KindFrame, Change: ChangeAdded, Frame: &cp, FrameReq: id})
}

func (s *Store) dropOldestFrameLocked(fl *frameLog) {
	sz := frameSize(&fl.frames[0])
	fl.frames[0] = model.WSFrame{}
	fl.frames = fl.frames[1:]
	fl.bytes -= sz
	s.frameBytes -= sz
	fl.stats.Dropped++
	if cap(fl.frames) > 4*s.limits.MaxFramesPerConn {
		fl.frames = append([]model.WSFrame(nil), fl.frames...)
	}
}

func (s *Store) dropFramesLocked(id uint64) {
	if fl, ok := s.frames[id]; ok {
		s.frameBytes -= fl.bytes
		delete(s.frames, id)
	}
}

// Frames returns up to limit of the newest frames of a connection with
// Seq > afterSeq (chronological), the total matching, and the connection's
// stats. direction filters by "sent"/"received" when non-empty.
func (s *Store) Frames(id uint64, afterSeq uint64, direction string, limit int) (items []model.WSFrame, total int, stats model.WSStats) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	fl := s.frames[id]
	if fl == nil {
		return nil, 0, model.WSStats{}
	}
	for i := len(fl.frames) - 1; i >= 0; i-- {
		f := fl.frames[i]
		if f.Seq <= afterSeq {
			break
		}
		if direction != "" && f.Direction != direction {
			continue
		}
		total++
		if limit <= 0 || len(items) < limit {
			items = append(items, f)
		}
	}
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items, total, fl.stats
}

// FrameStats returns a connection's frame statistics.
func (s *Store) FrameStats(id uint64) (model.WSStats, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	fl, ok := s.frames[id]
	if !ok {
		return model.WSStats{}, false
	}
	return fl.stats, true
}
