package tools

// These projections admit only fields with an operational use. Upstream
// client details, configuration and unrelated sensors are discarded
// during decoding rather than copied into the output.
type resources struct {
	UsedGiB  *float64 `json:"used_gib,omitempty"`
	TotalGiB *float64 `json:"total_gib,omitempty"`
	UsedPct  *float64 `json:"used_pct,omitempty"`
}

type clusterSummary struct {
	SampledAt int64 `json:"sampled_at"`
	AgeSec    int64 `json:"age_sec"`
	Nodes     []struct {
		Name       string    `json:"name"`
		CPUPercent *float64  `json:"cpu_pct,omitempty"`
		Load1      *float64  `json:"load1,omitempty"`
		Ready      *bool     `json:"ready,omitempty"`
		RAM        resources `json:"ram"`
		Disk       resources `json:"disk"`
		DiskGrowth *float64  `json:"disk_delta_24h_bytes,omitempty"`
		Errors     []string  `json:"errors,omitempty"`
	} `json:"nodes"`
	Cudy struct {
		Connected *bool    `json:"connected,omitempty"`
		Band      *float64 `json:"band,omitempty"`
		CAActive  *bool    `json:"ca_active,omitempty"`
		Signal    signal   `json:"signal"`
		AgeSec    *int64   `json:"age_sec,omitempty"`
		Quota     struct {
			UsedGiB *float64 `json:"used_gib,omitempty"`
			CapGiB  *float64 `json:"cap_gib,omitempty"`
			UsedPct *float64 `json:"used_pct,omitempty"`
		} `json:"quota"`
	} `json:"cudy"`
	Sensors struct {
		TempC          *float64 `json:"temp_c,omitempty"`
		Humidity       *float64 `json:"humidity_pct,omitempty"`
		Light          *float64 `json:"light_raw,omitempty"`
		Classification string   `json:"light_classification,omitempty"`
	} `json:"sensors"`
	Watchdog struct {
		Counts struct {
			Critical    int `json:"critical"`
			Major       int `json:"major"`
			Minor       int `json:"minor"`
			Info        int `json:"info"`
			Unavailable int `json:"unavailable"`
		} `json:"counts"`
		Active []alarmStatus `json:"active_alarms"`
	} `json:"watchdog"`
	Cassetto *struct {
		Reachable bool     `json:"reachable"`
		Connected bool     `json:"cloud_connected"`
		Staged    int64    `json:"staged"`
		Errors    int64    `json:"errors"`
		Queued    int64    `json:"queued"`
		Usage     *float64 `json:"pvc_used_pct,omitempty"`
	} `json:"cassetto,omitempty"`
}

type alarmStatus struct {
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
}

type watchdogAlerts struct {
	SampledAt int64 `json:"sampled_at"`
	Checks    []struct {
		RuleID       string `json:"rule_id"`
		Name         string `json:"name"`
		Status       string `json:"status"`
		Severity     string `json:"severity"`
		UpdatedAt    int64  `json:"updated_at"`
		DisplayValue string `json:"display_value,omitempty"`
		Message      string `json:"message,omitempty"`
	} `json:"checks"`
	Alerts []watchdogEvent `json:"alerts"`
}

type watchdogEvent struct {
	alarmStatus
	Domain    string `json:"domain"`
	Category  string `json:"category"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

type signal struct {
	RSRP *float64 `json:"rsrp,omitempty"`
	RSRQ *float64 `json:"rsrq,omitempty"`
	RSSI *float64 `json:"rssi,omitempty"`
	SINR *float64 `json:"sinr,omitempty"`
}

type cellular struct {
	signal
	Connected        *bool  `json:"connected,omitempty"`
	Band             *int64 `json:"band,omitempty"`
	CAActive         *bool  `json:"ca_active,omitempty"`
	CACount          *int64 `json:"ca_count,omitempty"`
	ConnectedSeconds *int64 `json:"connected_seconds,omitempty"`
	Timestamp        *int64 `json:"ts,omitempty"`
}

type usageResponse struct {
	Timestamp *int64 `json:"ts,omitempty"`
	Usage     *struct {
		CurrentBytes *int64 `json:"current_bytes,omitempty"`
		TotalBytes   *int64 `json:"total_bytes,omitempty"`
		MonthlyBytes *int64 `json:"monthly_bytes,omitempty"`
	} `json:"usage,omitempty"`
	Burn *struct {
		Available     bool    `json:"available"`
		Start         int64   `json:"start"`
		End           int64   `json:"end"`
		TotalWANBytes *int64  `json:"total_wan_bytes,omitempty"`
		BillableBytes *int64  `json:"billable_bytes,omitempty"`
		NightBytes    *int64  `json:"night_bytes,omitempty"`
		CoveragePct   float64 `json:"coverage_pct"`
		Daily         []struct {
			Start         int64 `json:"start_ts"`
			TotalBytes    int64 `json:"total_bytes"`
			BillableBytes int64 `json:"billable_bytes"`
			NightBytes    int64 `json:"night_bytes"`
		} `json:"daily,omitempty"`
	} `json:"burn,omitempty"`
}

type sensorState struct {
	DHT11 *struct {
		TempC     *float64 `json:"temp_c,omitempty"`
		Humidity  *float64 `json:"humidity_pct,omitempty"`
		Timestamp *int64   `json:"ts,omitempty"`
	} `json:"dht11,omitempty"`
	LDR *struct {
		Analog    *float64 `json:"analog,omitempty"`
		Timestamp *int64   `json:"ts,omitempty"`
	} `json:"ldr,omitempty"`
}

type freshness struct {
	LastSeen int64 `json:"last_seen"`
	Stale    bool  `json:"stale"`
}

type clusterOverview struct {
	GeneratedAt string `json:"generatedAt"`
	ReadOnly    bool   `json:"readOnly"`
	Nodes       []struct {
		Name     string            `json:"name"`
		Ready    bool              `json:"ready"`
		Version  string            `json:"version"`
		Arch     string            `json:"arch"`
		OS       string            `json:"os"`
		Capacity map[string]string `json:"capacity"`
	} `json:"nodes"`
	Workloads []struct {
		Kind      string   `json:"kind"`
		Namespace string   `json:"namespace"`
		Name      string   `json:"name"`
		Desired   int      `json:"desired"`
		Ready     int      `json:"ready"`
		Available int      `json:"available"`
		Updated   int      `json:"updated"`
		Images    []string `json:"images"`
	} `json:"workloads"`
	Pods []struct {
		Namespace  string   `json:"namespace"`
		Name       string   `json:"name"`
		Phase      string   `json:"phase"`
		Containers []string `json:"containers"`
		Restarts   int      `json:"restarts"`
	} `json:"pods"`
	Services []struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Type      string `json:"type"`
		ClusterIP string `json:"clusterIP"`
		Ports     []int  `json:"ports"`
	} `json:"services"`
	Automations []struct {
		Namespace        string `json:"namespace"`
		Name             string `json:"name"`
		Schedule         string `json:"schedule"`
		Suspended        bool   `json:"suspended"`
		Active           int    `json:"active"`
		LastScheduleTime string `json:"lastScheduleTime,omitempty"`
	} `json:"automations"`
	Runtime []struct {
		Namespace       string   `json:"namespace"`
		Name            string   `json:"name"`
		ResourceVersion string   `json:"resourceVersion"`
		Fields          []string `json:"fields"`
	} `json:"runtime"`
	Warnings []struct {
		Namespace string `json:"namespace"`
		Message   string `json:"message"`
		Reason    string `json:"reason,omitempty"`
		Kind      string `json:"kind,omitempty"`
		Name      string `json:"name,omitempty"`
	} `json:"warnings"`
}
