package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
)

// Keep these inputs independent of getArgs: configuration projections do not
// apply to monitoring and must not silently acquire meaning here.
type statusArgs struct {
	clusterArgs
	ID   *int64 `json:"id,omitempty" jsonschema:"Positive VMID. Omit when specifying name."`
	Name string `json:"name,omitempty" jsonschema:"Exact hostname. Omit when specifying id."`
}

func (a statusArgs) resolve(ctx context.Context, t target) (containerInfo, error) {
	return (getArgs{lxcArgs: lxcArgs{clusterArgs: a.clusterArgs}, ID: a.ID, Name: a.Name}).resolve(ctx, t)
}

type historyArgs struct {
	Timeframe string `json:"timeframe,omitempty" jsonschema:"hour, day (default), week, month or year."`
	CF        string `json:"cf,omitempty" jsonschema:"RRD consolidation: AVERAGE (default) or MAX."`
	Limit     *int   `json:"limit,omitempty" jsonschema:"Samples per page: 1 to 200; default 200."`
	Offset    int    `json:"offset,omitempty" jsonschema:"Zero-based sample offset in the returned upstream series."`
}
type nodeMetricsArgs struct {
	clusterArgs
	historyArgs
}
type lxcMetricsArgs struct {
	statusArgs
	historyArgs
}

type resourceUsage struct {
	CPU       *float64 `json:"cpu_fraction,omitempty"`
	Memory    *float64 `json:"memory_bytes,omitempty"`
	Disk      *float64 `json:"root_disk_bytes,omitempty"`
	NetIn     *float64 `json:"network_in_bytes,omitempty"`
	NetOut    *float64 `json:"network_out_bytes,omitempty"`
	DiskRead  *float64 `json:"disk_read_bytes,omitempty"`
	DiskWrite *float64 `json:"disk_write_bytes,omitempty"`
}
type resourceCapacity struct {
	CPU    *float64 `json:"cpu_cores,omitempty"`
	Memory *float64 `json:"memory_bytes,omitempty"`
	Disk   *float64 `json:"root_disk_bytes,omitempty"`
}
type monitoringStatus struct {
	Status     string           `json:"status"`
	Connection string           `json:"connection"`
	Node       string           `json:"node"`
	ID         int64            `json:"id,omitempty"`
	Name       string           `json:"name,omitempty"`
	PowerState string           `json:"power_state,omitempty"`
	ObservedAt int64            `json:"observed_at" jsonschema:"Server observation time as Unix seconds UTC, not an upstream sample timestamp."`
	Uptime     *float64         `json:"uptime_seconds,omitempty"`
	Usage      resourceUsage    `json:"usage"`
	Capacity   resourceCapacity `json:"capacity"`
}
type metricSample struct {
	Time        int64    `json:"time" jsonschema:"Upstream Unix seconds UTC."`
	CPU         *float64 `json:"cpu_fraction,omitempty"`
	Memory      *float64 `json:"memory_used_bytes,omitempty"`
	MemoryTotal *float64 `json:"memory_total_bytes,omitempty"`
	Disk        *float64 `json:"root_disk_used_bytes,omitempty"`
	DiskTotal   *float64 `json:"root_disk_total_bytes,omitempty"`
	NetIn       *float64 `json:"network_in_bytes_per_second,omitempty"`
	NetOut      *float64 `json:"network_out_bytes_per_second,omitempty"`
	DiskRead    *float64 `json:"disk_read_bytes_per_second,omitempty"`
	DiskWrite   *float64 `json:"disk_write_bytes_per_second,omitempty"`
}
type monitoringHistory struct {
	Status     string         `json:"status"`
	Connection string         `json:"connection"`
	Node       string         `json:"node"`
	ID         int64          `json:"id,omitempty"`
	Name       string         `json:"name,omitempty"`
	Timeframe  string         `json:"timeframe"`
	CF         string         `json:"cf"`
	Samples    []metricSample `json:"samples"`
	Total      int            `json:"total_samples"`
	NextOffset int            `json:"next_offset,omitempty"`
}

func monitoringData(ctx context.Context, t target, path string, params map[string]any, out any) error {
	raw, err := t.client.GetBytesCtx(ctx, path, params)
	if err != nil {
		return errors.New("cannot read monitoring data, check access and availability")
	}
	if len(raw) > 2<<20 {
		return errors.New("monitoring response exceeds size limit")
	}
	var envelope struct{ Data json.RawMessage }
	if json.Unmarshal(raw, &envelope) != nil || len(envelope.Data) == 0 || string(envelope.Data) == "null" || json.Unmarshal(envelope.Data, out) != nil {
		return errors.New("invalid monitoring response")
	}
	return nil
}

func monitoringNode(ctx context.Context, t target, want string) (string, error) {
	c, err := t.gate.cfg.connection(t.name)
	if err != nil {
		return "", err
	}
	if want != "" && !c.Nodes.Allows(want) || c.Nodes.DeniesAll() {
		return "", errors.New("node unavailable")
	}
	visible, err := proxmox.OnlineNodes(ctx, nodes.New(t.client), c.Nodes, want)
	if err != nil {
		return "", err
	}
	if len(visible) != 1 {
		return "", errors.New("select one online node")
	}
	return visible[0].Name, nil
}

func validMonitoring(values ...*float64) bool {
	for _, v := range values {
		if v != nil && *v < 0 {
			return false
		}
	}
	return true
}
func nodeStatus(ctx context.Context, t target, a clusterArgs) (monitoringStatus, error) {
	node, err := monitoringNode(ctx, t, a.Node)
	if err != nil {
		return monitoringStatus{}, err
	}
	var data struct {
		CPU, Uptime    *float64
		CPUInfo        struct{ CPUs *float64 }
		Memory, RootFS struct{ Used, Total *float64 }
	}
	if err := monitoringData(ctx, t, "/nodes/"+url.PathEscape(node)+"/status", nil, &data); err != nil {
		return monitoringStatus{}, err
	}
	if data.CPU == nil && data.Uptime == nil && data.CPUInfo.CPUs == nil && data.Memory.Used == nil && data.Memory.Total == nil && data.RootFS.Used == nil && data.RootFS.Total == nil {
		return monitoringStatus{}, errors.New("empty node monitoring response")
	}
	if !validMonitoring(data.CPU, data.Uptime, data.CPUInfo.CPUs, data.Memory.Used, data.Memory.Total, data.RootFS.Used, data.RootFS.Total) {
		return monitoringStatus{}, errors.New("invalid monitoring values")
	}
	return monitoringStatus{Status: "completed", Connection: t.name, Node: node, ObservedAt: time.Now().Unix(), Uptime: data.Uptime,
		Usage:    resourceUsage{CPU: data.CPU, Memory: data.Memory.Used, Disk: data.RootFS.Used},
		Capacity: resourceCapacity{CPU: data.CPUInfo.CPUs, Memory: data.Memory.Total, Disk: data.RootFS.Total}}, nil
}
func lxcStatus(ctx context.Context, t target, a statusArgs) (monitoringStatus, error) {
	c, err := a.resolve(ctx, t)
	if err != nil {
		return monitoringStatus{}, err
	}
	var data struct {
		VMID                                                                              json.Number
		Name, Status                                                                      string
		CPU, CPUs, Mem, MaxMem, Disk, MaxDisk, NetIn, NetOut, DiskRead, DiskWrite, Uptime *float64
	}
	path := fmt.Sprintf("/nodes/%s/lxc/%d/status/current", url.PathEscape(c.Node), c.ID)
	if err := monitoringData(ctx, t, path, nil, &data); err != nil {
		return monitoringStatus{}, err
	}
	id, err := data.VMID.Int64()
	if err != nil || id != c.ID || data.Name != "" && c.Name != "" && data.Name != c.Name || !slices.Contains([]string{"running", "stopped"}, data.Status) || !validMonitoring(data.CPU, data.CPUs, data.Mem, data.MaxMem, data.Disk, data.MaxDisk, data.NetIn, data.NetOut, data.DiskRead, data.DiskWrite, data.Uptime) {
		return monitoringStatus{}, errors.New("invalid container monitoring response, refresh lxc_list")
	}
	if data.Name != "" {
		c.Name = data.Name
	}
	return monitoringStatus{Status: "completed", Connection: t.name, Node: c.Node, ID: c.ID, Name: c.Name, PowerState: data.Status, ObservedAt: time.Now().Unix(), Uptime: data.Uptime,
		Usage:    resourceUsage{CPU: data.CPU, Memory: data.Mem, Disk: data.Disk, NetIn: data.NetIn, NetOut: data.NetOut, DiskRead: data.DiskRead, DiskWrite: data.DiskWrite},
		Capacity: resourceCapacity{CPU: data.CPUs, Memory: data.MaxMem, Disk: data.MaxDisk}}, nil
}

func (a historyArgs) validate() (historyArgs, int, error) {
	if a.Timeframe == "" {
		a.Timeframe = "day"
	}
	if a.CF == "" {
		a.CF = "AVERAGE"
	}
	limit := value(a.Limit, 200)
	if !slices.Contains([]string{"hour", "day", "week", "month", "year"}, a.Timeframe) || !slices.Contains([]string{"AVERAGE", "MAX"}, a.CF) || limit < 1 || limit > 200 || a.Offset < 0 {
		return a, 0, errors.New("expected timeframe hour/day/week/month/year, cf AVERAGE/MAX, limit 1 to 200 and non-negative offset")
	}
	return a, limit, nil
}
func nodeMetrics(ctx context.Context, t target, a nodeMetricsArgs) (monitoringHistory, error) {
	h, limit, err := a.historyArgs.validate()
	if err != nil {
		return monitoringHistory{}, err
	}
	node, err := monitoringNode(ctx, t, a.Node)
	if err != nil {
		return monitoringHistory{}, err
	}
	return readHistory(ctx, t, node, containerInfo{}, h, limit)
}
func lxcMetrics(ctx context.Context, t target, a lxcMetricsArgs) (monitoringHistory, error) {
	h, limit, err := a.historyArgs.validate()
	if err != nil {
		return monitoringHistory{}, err
	}
	c, err := a.resolve(ctx, t)
	if err != nil {
		return monitoringHistory{}, err
	}
	return readHistory(ctx, t, c.Node, c, h, limit)
}
func readHistory(ctx context.Context, t target, node string, c containerInfo, a historyArgs, limit int) (monitoringHistory, error) {
	path := "/nodes/" + url.PathEscape(node)
	if c.ID != 0 {
		path += fmt.Sprintf("/lxc/%d", c.ID)
	}
	var rows []struct {
		Time                                                                                                        *int64
		CPU, MemUsed, MemTotal, RootUsed, RootTotal, Mem, MaxMem, Disk, MaxDisk, NetIn, NetOut, DiskRead, DiskWrite *float64
	}
	if err := monitoringData(ctx, t, path+"/rrddata", map[string]any{"timeframe": a.Timeframe, "cf": a.CF}, &rows); err != nil {
		return monitoringHistory{}, err
	}
	if len(rows) > 4096 {
		return monitoringHistory{}, errors.New("monitoring series exceeds sample limit")
	}
	samples := make([]metricSample, 0, min(len(rows), limit))
	var previous int64
	for i, row := range rows {
		if row.Time == nil || *row.Time < 0 || i > 0 && *row.Time <= previous {
			return monitoringHistory{}, errors.New("invalid monitoring sample timestamps")
		}
		previous = *row.Time
		sample := metricSample{Time: *row.Time, CPU: row.CPU, NetIn: row.NetIn, NetOut: row.NetOut}
		if c.ID == 0 {
			sample.Memory = row.MemUsed
			sample.MemoryTotal = row.MemTotal
			sample.Disk = row.RootUsed
			sample.DiskTotal = row.RootTotal
		} else {
			sample.Memory = row.Mem
			sample.MemoryTotal = row.MaxMem
			sample.Disk = row.Disk
			sample.DiskTotal = row.MaxDisk
			sample.DiskRead = row.DiskRead
			sample.DiskWrite = row.DiskWrite
		}
		if !validMonitoring(sample.CPU, sample.Memory, sample.MemoryTotal, sample.Disk, sample.DiskTotal, sample.NetIn, sample.NetOut, sample.DiskRead, sample.DiskWrite) {
			return monitoringHistory{}, errors.New("invalid monitoring sample values")
		}
		if i >= a.Offset && len(samples) < limit {
			samples = append(samples, sample)
		}
	}
	out := monitoringHistory{Status: "completed", Connection: t.name, Node: node, ID: c.ID, Name: c.Name, Timeframe: a.Timeframe, CF: a.CF, Samples: samples, Total: len(rows)}
	if a.Offset < len(rows) && len(samples) < len(rows)-a.Offset {
		out.NextOffset = a.Offset + len(samples)
	}
	return out, nil
}
