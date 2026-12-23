package main

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

type recordingState struct {
	Recording bool   `json:"recording"`
	ID        string `json:"id"`
}

func manualRecording(s *api.Session) bool {
	// The native UI distinguishes implicit scope sessions by name.
	return s != nil && s.Recording && s.Name != "scope"
}

func recordingJSON(s *api.Session) (string, error) {
	state := recordingState{}
	if manualRecording(s) {
		if strings.TrimSpace(s.ID) == "" {
			return "", errors.New("recording session has no ID")
		}
		state = recordingState{Recording: true, ID: s.ID}
	}
	data, err := json.Marshal(state)
	return string(data), err
}

func (b *Bridge) currentRecording() (*api.Session, error) {
	if b == nil || b.client == nil {
		return nil, errors.New("recording client unavailable")
	}
	s, err := b.client.CurrentSession(b.ctx)
	if err != nil {
		// API errors can contain response content. Keep it out of the bridge.
		return nil, errors.New("could not read current recording session")
	}
	return s, nil
}

func (b *Bridge) RecordingState() (string, error) {
	s, err := b.currentRecording()
	if err != nil {
		return "", err
	}
	return recordingJSON(s)
}

func (b *Bridge) StartRecording() (string, error) {
	s, err := b.currentRecording()
	if err != nil {
		return "", err
	}
	if manualRecording(s) {
		return recordingJSON(s)
	}

	started, err := b.client.StartRecording(b.ctx, "Recording "+time.Now().Format("15:04"))
	if err != nil {
		return "", errors.New("could not start recording")
	}
	if !manualRecording(&started) {
		return "", errors.New("recording session was not started")
	}
	return recordingJSON(&started)
}

func (b *Bridge) StopRecording(id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", errors.New("recording session ID is required")
	}
	s, err := b.currentRecording()
	if err != nil {
		return "", err
	}
	if !manualRecording(s) || s.ID != id {
		return "", errors.New("recording session is no longer current")
	}

	// Pass the confirmed ID explicitly so the client cannot stop a different
	// current session if the daemon changes sessions after our lookup.
	stopped, err := b.client.StopRecording(b.ctx, s.ID)
	if err != nil {
		return "", errors.New("could not stop recording")
	}
	if stopped.ID != s.ID || stopped.Recording {
		return "", errors.New("recording session stop was not confirmed")
	}
	return recordingJSON(nil)
}
