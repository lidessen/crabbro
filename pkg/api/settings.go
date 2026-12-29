package api

// SettingEntry describes one scalar daemon configuration key, its effective
// runtime value, persisted value (if set), built-in default, value source
// ("default" | "file" | "legacy" | "flag"), and apply mode
// ("live" | "gateway-reload" | "restart-required").
type SettingEntry struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	ApplyMode   string `json:"applyMode"`
	Description string `json:"description"`
	Value       any    `json:"value"`
	Saved       any    `json:"saved,omitempty"`
	Default     any    `json:"default"`
	Source      string `json:"source"`
}

// SettingsResponse is returned by GET /v1/settings.
type SettingsResponse struct {
	Path     string         `json:"path"`
	Settings []SettingEntry `json:"settings"`
}

// SettingsPatchRequest is the body for PATCH /v1/settings.
// Setting a key's value to null unsets it from ~/.crabbro/config.yaml.
type SettingsPatchRequest struct {
	Settings map[string]any `json:"settings"`
}

// SettingsPatchResponse is returned by PATCH /v1/settings.
type SettingsPatchResponse struct {
	Path            string         `json:"path"`
	Settings        []SettingEntry `json:"settings"`
	Applied         []string       `json:"applied,omitempty"`
	RestartRequired []string       `json:"restartRequired,omitempty"`
}
