package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/InazumaV/V2bX/common/onlinestat"
	"github.com/InazumaV/V2bX/limiter"
	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

var onlineOpts struct {
	dir        string
	perDevice  int
	maxDevices int
	top        int
	uid        int
	json       bool
}

var onlineCommand = cobra.Command{
	Use:   "online",
	Short: "Rank the online users by connections and estimate their devices",
	Long: `Reads the snapshots that every running V2bX process writes every 10s and
ranks the online users of all nodes by their open connections.

The device estimate is max(distinct IPs, ceil(connections / --per-device)):
one device rarely keeps more than a few dozen proxied connections open, so an
account shared by many people shows up with far more connections or IPs than
one device would.`,
	Args: cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		return runOnline(os.Stdout, time.Now())
	},
}

func init() {
	f := onlineCommand.Flags()
	f.StringVar(&onlineOpts.dir, "dir", onlinestat.Dir(), "snapshot directory")
	f.IntVar(&onlineOpts.perDevice, "per-device", 30, "connections one device typically keeps open")
	f.IntVar(&onlineOpts.maxDevices, "max-devices", 3, "devices above which a user without a panel device limit is flagged")
	f.IntVar(&onlineOpts.top, "top", 30, "number of users to show (0 for all)")
	f.IntVar(&onlineOpts.uid, "uid", 0, "show the nodes and IPs of one user")
	f.BoolVar(&onlineOpts.json, "json", false, "print the ranking as JSON")
	command.AddCommand(&onlineCommand)
}

// startOnlineSnapshots writes the snapshot of this process until stop is
// called, which also removes it so a stopped instance does not linger.
func startOnlineSnapshots(configPath string) (stop func()) {
	dir := onlinestat.Dir()
	instance := onlinestat.InstanceName(configPath)
	done := make(chan struct{})
	finished := make(chan struct{})
	write := func() {
		if err := onlinestat.Write(dir, limiter.OnlineSnapshot(instance, os.Getpid(), time.Now())); err != nil {
			log.WithField("err", err).Debug("Write online snapshot failed")
		}
	}
	go func() {
		defer close(finished)
		t := time.NewTicker(onlinestat.Interval)
		defer t.Stop()
		write()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				write()
			}
		}
	}()
	return func() {
		close(done)
		<-finished
		onlinestat.Remove(dir, instance)
	}
}

type rankedUser struct {
	UID         int             `json:"uid"`
	Name        string          `json:"name,omitempty"`
	Nodes       []string        `json:"nodes"`
	Conns       int             `json:"conns"`
	IPs         []onlinestat.IP `json:"ips"`
	DeviceLimit int             `json:"device_limit,omitempty"`
	Devices     int             `json:"estimated_devices"`
	Status      string          `json:"status"`
}

const (
	statusOK      = "ok"
	statusSuspect = "suspect"
	statusOver    = "over_limit"
)

// estimateDevices: each distinct IP is at least one device, and a device rarely
// holds more than perDevice connections, whichever says more devices wins.
func estimateDevices(conns, ips, perDevice int) int {
	if perDevice < 1 {
		perDevice = 1
	}
	byConns := (conns + perDevice - 1) / perDevice
	if ips > byConns {
		return ips
	}
	return byConns
}

func deviceStatus(devices, deviceLimit, maxDevices int) string {
	if deviceLimit > 0 {
		if devices > deviceLimit {
			return statusOver
		}
		return statusOK
	}
	if maxDevices > 0 && devices > maxDevices {
		return statusSuspect
	}
	return statusOK
}

// rankOnlineUsers merges a uid seen by several nodes or processes into one row,
// since sharing an account shows up across nodes too.
func rankOnlineUsers(snaps []onlinestat.Snapshot, perDevice, maxDevices int) []rankedUser {
	type acc struct {
		rankedUser
		nodes map[string]bool
		ips   map[string]int
	}
	byUID := make(map[int]*acc)
	for _, s := range snaps {
		for _, u := range s.Users {
			a, ok := byUID[u.UID]
			if !ok {
				a = &acc{rankedUser: rankedUser{UID: u.UID}, nodes: map[string]bool{}, ips: map[string]int{}}
				byUID[u.UID] = a
			}
			if a.Name == "" {
				a.Name = u.Name
			}
			if u.DeviceLimit > a.DeviceLimit {
				a.DeviceLimit = u.DeviceLimit
			}
			a.nodes[u.Node] = true
			a.Conns += u.Conns
			for _, ip := range u.IPs {
				a.ips[ip.IP] += ip.Conns
			}
		}
	}
	out := make([]rankedUser, 0, len(byUID))
	for _, a := range byUID {
		r := a.rankedUser
		for n := range a.nodes {
			r.Nodes = append(r.Nodes, n)
		}
		sort.Strings(r.Nodes)
		for ip, c := range a.ips {
			r.IPs = append(r.IPs, onlinestat.IP{IP: ip, Conns: c})
		}
		sort.Slice(r.IPs, func(i, j int) bool {
			if r.IPs[i].Conns != r.IPs[j].Conns {
				return r.IPs[i].Conns > r.IPs[j].Conns
			}
			return r.IPs[i].IP < r.IPs[j].IP
		})
		r.Devices = estimateDevices(r.Conns, len(r.IPs), perDevice)
		r.Status = deviceStatus(r.Devices, r.DeviceLimit, maxDevices)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Conns != out[j].Conns {
			return out[i].Conns > out[j].Conns
		}
		if len(out[i].IPs) != len(out[j].IPs) {
			return len(out[i].IPs) > len(out[j].IPs)
		}
		return out[i].UID < out[j].UID
	})
	return out
}

func statusText(status string) string {
	switch status {
	case statusOver:
		return "超限"
	case statusSuspect:
		return "可疑"
	default:
		return "正常"
	}
}

func runOnline(w io.Writer, now time.Time) error {
	snaps, stale, err := onlinestat.ReadAll(onlineOpts.dir, now, onlinestat.MaxAge)
	if err != nil {
		return err
	}
	if len(snaps) == 0 {
		fmt.Fprintf(w, "没有可用的在线统计 (%s)：V2bX 未运行，或运行中的版本早于 v1.0.60\n", onlineOpts.dir)
		if stale > 0 {
			fmt.Fprintf(w, "跳过了 %d 个超过 %s 未更新的快照\n", stale, onlinestat.MaxAge)
		}
		return nil
	}
	users := rankOnlineUsers(snaps, onlineOpts.perDevice, onlineOpts.maxDevices)

	if onlineOpts.uid != 0 {
		for _, u := range users {
			if u.UID == onlineOpts.uid {
				return printOnlineUser(w, u)
			}
		}
		fmt.Fprintf(w, "uid=%d 当前不在线\n", onlineOpts.uid)
		return nil
	}
	if onlineOpts.json {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(users)
	}

	totalConns, flagged := 0, 0
	for _, u := range users {
		totalConns += u.Conns
		if u.Status != statusOK {
			flagged++
		}
	}
	instances := make([]string, 0, len(snaps))
	for _, s := range snaps {
		instances = append(instances, s.Instance)
	}
	fmt.Fprintf(w, "实例: %s | 在线用户: %d | 连接总数: %d | 超限/可疑: %d\n",
		strings.Join(instances, ", "), len(users), totalConns, flagged)
	if stale > 0 {
		fmt.Fprintf(w, "跳过了 %d 个超过 %s 未更新的快照\n", stale, onlinestat.MaxAge)
	}
	fmt.Fprintln(w)

	shown := users
	if onlineOpts.top > 0 && len(shown) > onlineOpts.top {
		shown = shown[:onlineOpts.top]
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tUID\tCONNS\tIPS\tDEVICES\tLIMIT\tNODES\tUSER\tSTATUS")
	for i, u := range shown {
		limit := "-"
		if u.DeviceLimit > 0 {
			limit = fmt.Sprint(u.DeviceLimit)
		}
		name := u.Name
		if name == "" {
			name = "-"
		}
		fmt.Fprintf(tw, "%d\t%d\t%d\t%d\t%d\t%s\t%d\t%s\t%s\n",
			i+1, u.UID, u.Conns, len(u.IPs), u.Devices, limit, len(u.Nodes), name, statusText(u.Status))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(shown) < len(users) {
		fmt.Fprintf(w, "... 还有 %d 个用户，--top 0 显示全部\n", len(users)-len(shown))
	}
	fmt.Fprintf(w, "\nCONNS=当前打开的代理连接数  IPS=不同来源 IP 数  DEVICES=估算设备数 max(IPS, ⌈CONNS/%d⌉)\n", onlineOpts.perDevice)
	fmt.Fprintf(w, "LIMIT=面板设备限制  超限=估算设备数超过面板限制  可疑=未设限制且估算超过 %d 台\n", onlineOpts.maxDevices)
	fmt.Fprintln(w, "查看某个用户的 IP 和节点: v2bx online --uid <UID>")
	return nil
}

func printOnlineUser(w io.Writer, u rankedUser) error {
	fmt.Fprintf(w, "用户: %s\n", limiter.UserLabel(u.UID, u.Name))
	limit := "未设置"
	if u.DeviceLimit > 0 {
		limit = fmt.Sprint(u.DeviceLimit)
	}
	fmt.Fprintf(w, "连接数: %d  IP 数: %d  估算设备: %d  面板设备限制: %s  状态: %s\n",
		u.Conns, len(u.IPs), u.Devices, limit, statusText(u.Status))
	fmt.Fprintf(w, "节点: %s\n\n", strings.Join(u.Nodes, ", "))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "IP\tCONNS")
	for _, ip := range u.IPs {
		fmt.Fprintf(tw, "%s\t%d\n", ip.IP, ip.Conns)
	}
	return tw.Flush()
}
