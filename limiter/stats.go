package limiter

import (
	"sort"
	"time"

	"github.com/InazumaV/V2bX/common/onlinestat"
)

type onlineRecord struct {
	taguuid string
	entry   OnlineEntry
}

func (r *OnlineRegistry) records() []onlineRecord {
	r.mu.Lock()
	out := make([]onlineRecord, 0, len(r.m))
	for key, e := range r.m {
		out = append(out, onlineRecord{taguuid: key.taguuid, entry: *e})
	}
	r.mu.Unlock()
	return out
}

// onlineUsers groups the online devices of this limiter by user. Conns is the
// number of proxied connections open right now; cores without a connection
// lifecycle (hysteria2) only report IPs.
func (l *Limiter) onlineUsers(tag string) []onlinestat.User {
	byUser := make(map[string]*onlinestat.User)
	for _, rec := range l.Online.records() {
		if rec.entry.UID == 0 || rec.entry.IP == "" {
			continue
		}
		u, ok := byUser[rec.taguuid]
		if !ok {
			u = &onlinestat.User{Node: tag, UID: rec.entry.UID}
			if v, ok := l.UserLimitInfo.Load(rec.taguuid); ok {
				if info, ok := v.(*UserLimitInfo); ok {
					u.Name = info.Name
					u.DeviceLimit = info.DeviceLimit
				}
			}
			byUser[rec.taguuid] = u
		}
		u.Conns += rec.entry.Refs
		u.IPs = append(u.IPs, onlinestat.IP{IP: rec.entry.IP, Conns: rec.entry.Refs})
		if rec.entry.LastSeen.After(u.LastSeen) {
			u.LastSeen = rec.entry.LastSeen
		}
	}
	out := make([]onlinestat.User, 0, len(byUser))
	for _, u := range byUser {
		sort.Slice(u.IPs, func(i, j int) bool {
			if u.IPs[i].Conns != u.IPs[j].Conns {
				return u.IPs[i].Conns > u.IPs[j].Conns
			}
			return u.IPs[i].IP < u.IPs[j].IP
		})
		out = append(out, *u)
	}
	return out
}

// OnlineSnapshot collects the online users of every node of this process.
func OnlineSnapshot(instance string, pid int, now time.Time) *onlinestat.Snapshot {
	limitLock.RLock()
	tags := make([]string, 0, len(limiter))
	limiters := make([]*Limiter, 0, len(limiter))
	for tag, l := range limiter {
		tags = append(tags, tag)
		limiters = append(limiters, l)
	}
	limitLock.RUnlock()

	s := &onlinestat.Snapshot{Instance: instance, PID: pid, UpdatedAt: now, Users: []onlinestat.User{}}
	for i, l := range limiters {
		s.Users = append(s.Users, l.onlineUsers(tags[i])...)
	}
	sort.Slice(s.Users, func(i, j int) bool {
		if s.Users[i].Conns != s.Users[j].Conns {
			return s.Users[i].Conns > s.Users[j].Conns
		}
		if s.Users[i].UID != s.Users[j].UID {
			return s.Users[i].UID < s.Users[j].UID
		}
		return s.Users[i].Node < s.Users[j].Node
	})
	return s
}
