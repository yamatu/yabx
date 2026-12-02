package node

import (
	"fmt"
	"sort"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/netutil"
	"github.com/InazumaV/V2bX/common/serverstatus"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) reportUserTrafficTask() (err error) {
	// One snapshot for the whole report: the node info monitor can swap the tag
	// and the user list while this runs, and a report mixing the old tag with the
	// new users would credit the usage of one node to another.
	tag := c.getTag()
	users := c.getUsers()

	// Get User traffic
	userTraffic := make([]panel.UserTraffic, 0)
	reportedUID := make(map[int]struct{})
	// Usage that was taken out of the core counters, kept so it can be put back
	// when the panel does not accept the report.
	readUsage := make([]readUserUsage, 0, len(users))
	for i := range users {
		up, down := c.server.GetUserTraffic(tag, users[i].Uuid, true)
		if up > 0 || down > 0 {
			if c.dynamicSpeedLimitEnabled() {
				c.addTraffic(users[i].Uuid, up+down)
			}
			readUsage = append(readUsage, readUserUsage{uuid: users[i].Uuid, up: up, down: down})
			userTraffic = append(userTraffic, panel.UserTraffic{
				UID:      users[i].Id,
				Upload:   up,
				Download: down})
			reportedUID[users[i].Id] = struct{}{}
		}
	}

	onlineDevice, err := c.getOnlineUsers()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": c.getTag(),
			"err": err,
		}).Info("Get online users failed")
	} else {
		onlineDevice = dedupeOnlineUsersByIP(onlineDevice)
		// Only report users whose period traffic reaches DeviceOnlineMinTraffic.
		// Keep traffic filter behavior for ppanel only.
		// XBoard/UniProxy expects real-time online device reporting even with tiny traffic.
		result := make([]panel.OnlineUser, 0, len(onlineDevice))
		nocountUID := make(map[int]struct{})
		applyTrafficFilter := c.apiClient.PanelType == "ppanel" && c.Options.DeviceOnlineMinTraffic > 0
		if applyTrafficFilter {
			for _, traffic := range userTraffic {
				total := traffic.Upload + traffic.Download
				if total < int64(c.Options.DeviceOnlineMinTraffic*1000) {
					nocountUID[traffic.UID] = struct{}{}
				}
			}
		}
		for _, online := range onlineDevice {
			if _, ok := nocountUID[online.UID]; !ok {
				result = append(result, online)
			}
		}
		data := buildOnlineIPPayload(result, users)

		// XBoard's /alive only writes the devices it receives: a user that is no
		// longer reported keeps the previous online_count / user_devices entry
		// until the panel side TTL (300s) or the cleanup command (10min) kicks in.
		// Explicitly submit an empty device list for users that just went offline
		// (setDevices(uid, node, [])) so the panel recomputes online_count and the
		// per user online state on the next report.
		cleared := 0
		if c.apiClient.PanelType != "ppanel" {
			for _, uid := range c.trackOnlineTransition(result) {
				data[uid] = []string{}
				cleared++
			}
		}

		// XBoard node online count is based on /push payload count.
		// Include zero-traffic online users for non-ppanel to keep node online count aligned with online users.
		if c.apiClient.PanelType != "ppanel" {
			for _, onlineuser := range result {
				uid := onlineuser.UID
				if _, ok := reportedUID[uid]; !ok {
					userTraffic = append(userTraffic, panel.UserTraffic{UID: uid, Upload: 0, Download: 0})
					reportedUID[uid] = struct{}{}
				}
			}
		}

		if err = c.apiClient.ReportNodeOnlineUsers(&data); err != nil {
			log.WithFields(log.Fields{
				"tag": c.getTag(),
				"err": err,
			}).Info("Report online users failed")
		} else {
			log.WithField("tag", c.getTag()).Infof("Total %d online users, %d Reported, %d Cleared", len(onlineDevice), len(result), cleared)
		}
	}

	if len(userTraffic) > 0 {
		err = c.apiClient.ReportUserTraffic(userTraffic)
		if err != nil {
			// The panel applies traffic as an increment (XBoard: incrementEach) and
			// the counters were reset when they were read, so dropping the report
			// loses the usage silently: it is never billed and the user's quota is
			// never consumed. Put it back and let the next round report it again.
			for i := range readUsage {
				c.server.RestoreUserTraffic(tag, readUsage[i].uuid, readUsage[i].up, readUsage[i].down)
			}
			log.WithFields(log.Fields{
				"tag": c.getTag(),
				"err": err,
			}).Info("Report user traffic failed, the usage is reported again on the next round")
		} else {
			log.WithField("tag", c.getTag()).Infof("Report %d users traffic", len(userTraffic))
		}
	}

	status, statusErr := serverstatus.GetSystemStatus()
	if statusErr != nil {
		log.WithFields(log.Fields{
			"tag": c.getTag(),
			"err": statusErr,
		}).Warn("Get system status failed")
	}

	nodeStatus := &panel.NodeStatus{}
	if status != nil {
		nodeStatus.CPU = status.CPU
		nodeStatus.Uptime = status.Uptime
		nodeStatus.MemTotal = status.MemTotal
		nodeStatus.MemUsed = status.MemUsed
		nodeStatus.SwapTotal = status.SwapTotal
		nodeStatus.SwapUsed = status.SwapUsed
		nodeStatus.DiskTotal = status.DiskTotal
		nodeStatus.DiskUsed = status.DiskUsed
		if status.MemTotal > 0 {
			nodeStatus.Mem = float64(status.MemUsed) / float64(status.MemTotal) * 100
		}
		if status.DiskTotal > 0 {
			nodeStatus.Disk = float64(status.DiskUsed) / float64(status.DiskTotal) * 100
		}
	}

	err = c.apiClient.ReportNodeStatus(nodeStatus)
	if err != nil {
		log.WithFields(log.Fields{
			"tag": c.getTag(),
			"err": err,
		}).Info("Report node status failed")
	}

	userTraffic = nil
	return nil
}

// readUserUsage is a traffic sample taken from a core counter with reset=true,
// together with the uuid it belongs to so a failed report can be undone.
type readUserUsage struct {
	uuid string
	up   int64
	down int64
}

// syncOnlineUsersTask refreshes the panel side device count (alivelist) used to
// enforce per-user device limits.
//
// Online devices are reported from reportUserTrafficTask so that the /alive
// payload and the /push online count always come from the same snapshot. Having
// two tasks post /alive with different sources made XBoard's setDevices wipe and
// rewrite the device set on every run, which produced a fluctuating count.
func (c *Controller) syncOnlineUsersTask() error {
	l := c.getLimiter()
	if l == nil {
		return nil
	}

	aliveMap, err := c.apiClient.GetUserAlive()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": c.getTag(),
			"err": err,
		}).Warn("Refresh synced alive list failed")
		return nil
	}

	l.SetAliveList(aliveMap)
	return nil
}

// trackOnlineTransition remembers which uids were reported online in the
// previous cycle and returns the ones that are no longer online.
//
// The result is used to submit an explicit empty device list for those users so
// the panel drops their stale online state immediately instead of waiting for
// its own TTL (XBoard keeps user_devices for 300s and only resets online_count
// from its cleanup command after 10 minutes).
func (c *Controller) trackOnlineTransition(current []panel.OnlineUser) []int {
	next := make(map[int]struct{}, len(current))
	for _, u := range current {
		if u.UID > 0 {
			next[u.UID] = struct{}{}
		}
	}

	c.onlineMu.Lock()
	defer c.onlineMu.Unlock()

	stale := make([]int, 0)
	for uid := range c.lastOnlineUIDs {
		if _, ok := next[uid]; !ok {
			stale = append(stale, uid)
		}
	}
	sort.Ints(stale)
	c.lastOnlineUIDs = next
	return stale
}

// dedupeOnlineUsersByIP removes duplicate (uid, ip) pairs.
//
// Deduplication MUST be scoped per user. XBoard counts devices per user
// (user_devices:{uid}) and already deduplicates by IP inside a user, so a global
// IP based dedupe drops every other user that shares an exit IP (NAT, same
// router, office network) and under-reports the online count.
func dedupeOnlineUsersByIP(users []panel.OnlineUser) []panel.OnlineUser {
	type onlineKey struct {
		uid int
		ip  string
	}
	seen := make(map[onlineKey]struct{}, len(users))
	result := make([]panel.OnlineUser, 0, len(users))
	for _, onlineUser := range users {
		ip := netutil.NormalizeIP(onlineUser.IP)
		if ip == "" {
			continue
		}
		key := onlineKey{uid: onlineUser.UID, ip: ip}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, panel.OnlineUser{UID: onlineUser.UID, IP: ip})
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].UID != result[j].UID {
			return result[i].UID < result[j].UID
		}
		return result[i].IP < result[j].IP
	})
	return result
}

// dedupeOnlineIPMapByIP normalizes and removes duplicate (uid, ip) pairs while
// keeping the per-user grouping intact.
func dedupeOnlineIPMapByIP(data map[int][]string) map[int][]string {
	type onlineKey struct {
		uid int
		ip  string
	}
	seen := make(map[onlineKey]struct{})
	result := make(map[int][]string, len(data))

	uids := make([]int, 0, len(data))
	for uid := range data {
		uids = append(uids, uid)
	}
	sort.Ints(uids)

	for _, uid := range uids {
		for _, ip := range data[uid] {
			ip = netutil.NormalizeIP(ip)
			if ip == "" {
				continue
			}
			key := onlineKey{uid: uid, ip: ip}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			result[uid] = append(result[uid], ip)
		}
		sort.Strings(result[uid])
	}
	return result
}

func userCompareKey(user panel.UserInfo) string {
	return fmt.Sprintf("%d|%s|%d|%d|%s", user.Id, user.Uuid, user.SpeedLimit, user.DeviceLimit, user.DisplayName())
}

func compareUserList(old, new []panel.UserInfo) (deleted, added []panel.UserInfo) {
	oldMap := make(map[string]int)
	for i, user := range old {
		key := userCompareKey(user)
		oldMap[key] = i
	}

	for _, user := range new {
		key := userCompareKey(user)
		if _, exists := oldMap[key]; !exists {
			added = append(added, user)
		} else {
			delete(oldMap, key)
		}
	}

	for _, index := range oldMap {
		deleted = append(deleted, old[index])
	}

	return deleted, added
}

func buildOnlineIPPayload(onlineUsers []panel.OnlineUser, _ []panel.UserInfo) map[int][]string {
	data := make(map[int][]string, len(onlineUsers))
	for _, onlineuser := range onlineUsers {
		if onlineuser.IP == "" {
			continue
		}
		data[onlineuser.UID] = append(data[onlineuser.UID], onlineuser.IP)
	}
	return buildOnlineIPMapPayload(data, nil)
}

func buildOnlineIPMapPayload(data map[int][]string, _ []panel.UserInfo) map[int][]string {
	if data == nil {
		return map[int][]string{}
	}

	deduped := dedupeOnlineIPMapByIP(data)
	payload := make(map[int][]string, len(deduped))
	for uid, ips := range deduped {
		if len(ips) == 0 {
			continue
		}
		payload[uid] = append([]string(nil), ips...)
	}
	return payload
}
