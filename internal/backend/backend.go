package backend

import "context"

// Terminal represents a live terminal/agent reported by a backend.
type Terminal struct {
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
	Program string `json:"program,omitempty"`
	Folder  string `json:"folder,omitempty"`
	Status  string `json:"status,omitempty"`
	Doing   string `json:"doing,omitempty"`
	Title   string `json:"title,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Turn    int    `json:"turn"`
}

// Backend abstracts the terminal multiplexer/core driving agents.
type Backend interface {
	List(ctx context.Context) ([]Terminal, error)
}
