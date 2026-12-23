package main

type Relay struct {
	Host         string   `json:"host"`
	Port         int      `json:"port"`
	DownloadMbps *float64 `json:"download_mbps,omitempty"`
	UploadMbps   *float64 `json:"upload_mbps,omitempty"`
}

// EntryView is one landing as this device sees it. Address is set only for the
// landings added here; Conflict says that a remote landing uses the same port.
type EntryView struct {
	Route      string `json:"route"`
	Name       string `json:"name"`
	ListenPort int    `json:"listen_port"`
	Address    string `json:"address,omitempty"`
	Conflict   bool   `json:"conflict,omitempty"`
	Enabled    bool   `json:"enabled"`
}

type TunnelView struct {
	Configured        bool        `json:"configured"`
	Loaded            bool        `json:"loaded"`
	DisplayTunnelURL  string      `json:"display_tunnel_url"`
	DisplayLandingURL string      `json:"display_landing_url"`
	Name              string      `json:"name"`
	TunnelRevision    string      `json:"tunnel_revision"`
	LandingRevision   string      `json:"landing_revision"`
	SchedulerMode     string      `json:"scheduler_mode"`
	RelayCount        int         `json:"relay_count"`
	FetchedAt         string      `json:"fetched_at"`
	Status            string      `json:"status"`
	SyncFailed        bool        `json:"sync_failed"`
	Entries           []EntryView `json:"entries"`
	Local             []EntryView `json:"local"`
	// LineLimits is the configured download rate of each line in bytes per second.
	LineLimits []float64 `json:"line_limits"`
}

// EntryStatus is what the engine reports for one local entry.
type EntryStatus struct {
	Route       string `json:"route"`
	Name        string `json:"name"`
	ListenPort  int    `json:"listen_port"`
	Connections int64  `json:"connections"`
	UDPFlows    int64  `json:"udp_flows,omitempty"`
	Sent        uint64 `json:"sent"`
	Received    uint64 `json:"received"`
	Opened      uint64 `json:"opened"`
	Failed      uint64 `json:"failed,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

type SettingsView struct {
	BackgroundResident bool   `json:"background_resident"`
	AutomaticUpdates   bool   `json:"automatic_updates"`
	RemoteEnabled      bool   `json:"remote_enabled"`
	RemoteServer       string `json:"remote_server"`
	RemoteDeviceID     string `json:"remote_device_id"`
}

type EngineEvent struct {
	Kind                    string           `json:"kind"`
	Message                 string           `json:"message,omitempty"`
	Entries                 []EntryStatus    `json:"entries,omitempty"`
	RetryAfterSeconds       int              `json:"retry_after_seconds,omitempty"`
	RetryAttempt            int              `json:"retry_attempt,omitempty"`
	ConfiguredSchedulerMode string           `json:"configured_scheduler_mode,omitempty"`
	EffectiveSchedulerMode  string           `json:"effective_scheduler_mode,omitempty"`
	SchedulerSwitches       uint64           `json:"scheduler_switches,omitempty"`
	Paths                   int              `json:"paths,omitempty"`
	Connections             int64            `json:"connections,omitempty"`
	Sent                    int64            `json:"sent,omitempty"`
	Received                int64            `json:"received,omitempty"`
	Retransmits             uint64           `json:"retransmits,omitempty"`
	Dropped                 uint64           `json:"dropped,omitempty"`
	WindowWaits             uint64           `json:"window_waits,omitempty"`
	ReorderBytes            int64            `json:"reorder_bytes,omitempty"`
	ReorderPeak             int64            `json:"reorder_peak,omitempty"`
	PendingBytes            int64            `json:"pending_bytes,omitempty"`
	DownRate                float64          `json:"down_rate"` // bytes per second, measured here
	UpRate                  float64          `json:"up_rate"`
	PathStats               []PathMetric     `json:"path_stats,omitempty"`
	Resources               *ResourceMetric  `json:"resources,omitempty"`
	Lifecycle               *LifecycleMetric `json:"lifecycle,omitempty"`
}

type PathMetric struct {
	ID                  int     `json:"id"`
	Address             string  `json:"address"`
	Connected           bool    `json:"connected"`
	Role                string  `json:"role,omitempty"`
	RoleReason          string  `json:"role_reason,omitempty"`
	RTTMS               float64 `json:"rtt_ms"`
	GoodputBPS          float64 `json:"goodput_bps"`
	MeasuredDeliveryBPS float64 `json:"measured_delivery_bps,omitempty"`
	DeliverySamples     uint64  `json:"delivery_samples,omitempty"`
	QueueBytes          int64   `json:"queue_bytes"`
	OutstandingBytes    int64   `json:"outstanding_bytes"`
	BudgetBytes         int64   `json:"budget_bytes,omitempty"`
	DialAttempts        uint64  `json:"dial_attempts,omitempty"`
	Errors              uint64  `json:"errors"`
	LastError           string  `json:"last_error,omitempty"`
	Sent                uint64  `json:"sent"`
	Received            uint64  `json:"received"`
	Connections         uint64  `json:"carrier_connections"`
	DisconnectedAt      string  `json:"disconnected_at,omitempty"`
	DownRate            float64 `json:"down_rate"` // bytes per second, measured here
	UpRate              float64 `json:"up_rate"`
}

type ResourceMetric struct {
	ActiveStreams              int   `json:"active_streams"`
	ClosingStreams             int   `json:"closing_streams,omitempty"`
	LocalConnections           int   `json:"local_connections,omitempty"`
	LifecycleOpening           int   `json:"lifecycle_opening,omitempty"`
	LifecycleOpenBidirectional int   `json:"lifecycle_open_bidirectional,omitempty"`
	LifecycleHalfClosed        int   `json:"lifecycle_half_closed,omitempty"`
	DataIdleOver30s            int   `json:"data_idle_over_30s,omitempty"`
	DataIdleOver1m             int   `json:"data_idle_over_1m,omitempty"`
	DataIdleOver5m             int   `json:"data_idle_over_5m,omitempty"`
	PendingFrames              int   `json:"pending_frames"`
	PendingFrameLimit          int   `json:"pending_frame_limit"`
	ReceiveCreditBytes         int64 `json:"receive_credit_bytes"`
	ReceiveCreditLimitBytes    int64 `json:"receive_credit_limit_bytes"`
	ReceiveAllocatedBytes      int64 `json:"receive_allocated_bytes"`
	ReceiveAllocatedLimitBytes int64 `json:"receive_allocated_limit_bytes"`
	DataPendingFrames          int   `json:"data_pending_frames,omitempty"`
	ControlPendingFrames       int   `json:"control_pending_frames,omitempty"`
	WindowBlockedWriters       int   `json:"window_blocked_writers,omitempty"`
}

type LifecycleMetric struct {
	StreamsOpened uint64 `json:"streams_opened,omitempty"`
	StreamsClosed uint64 `json:"streams_closed,omitempty"`
	CarrierJoins  uint64 `json:"carrier_joins,omitempty"`
	CarrierDrops  uint64 `json:"carrier_drops,omitempty"`
}

type RemoteView struct {
	Enabled   bool   `json:"enabled"`
	Connected bool   `json:"connected"`
	Status    string `json:"status"`
	DeviceID  string `json:"device_id"`
	Server    string `json:"server"`
}

type UpdateView struct {
	Automatic bool   `json:"automatic"`
	Status    string `json:"status"`
	Available bool   `json:"available"`
	Version   string `json:"version"`
}

type AppState struct {
	Version        string       `json:"version"`
	Platform       string       `json:"platform"`
	Running        bool         `json:"running"`
	Busy           bool         `json:"busy"`
	DesiredRunning bool         `json:"desired_running"`
	Status         string       `json:"status"`
	Problem        string       `json:"problem"`
	Settings       SettingsView `json:"settings"`
	Tunnel         TunnelView   `json:"tunnel"`
	Remote         RemoteView   `json:"remote"`
	Update         UpdateView   `json:"update"`
	Event          EngineEvent  `json:"event"`
	Logs           []string     `json:"logs"`
}
