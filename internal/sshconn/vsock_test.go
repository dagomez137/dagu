// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

func TestNewClientVsock(t *testing.T) {
	t.Parallel()

	bastion := func(host string) *BastionConfig {
		return &BastionConfig{Host: host, User: testUser, SSHAuth: ir.SSHAuth{Password: testPassword}}
	}
	tests := []struct {
		name    string
		host    string
		bastion *BastionConfig
		wantErr string
	}{
		{name: "Vsock", host: "vsock/3"},
		{name: "VsockBastion", host: "192.0.2.10", bastion: bastion("vsock/3")},
		{name: "NoCID", host: "vsock/guest", wantErr: `"vsock/guest" is not a vsock address`},
		{name: "ThroughBastion", host: "vsock/3", bastion: bastion("jump.example.com"), wantErr: ir.ErrVsockBastion.Error()},
		{name: "ThroughVsockBastion", host: "vsock/3", bastion: bastion("vsock/4"), wantErr: ir.ErrVsockBastion.Error()},
		{name: "BastionNoCID", host: "192.0.2.10", bastion: bastion("vsock/"), wantErr: `bastion: "vsock/" is not a vsock address`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewClient(context.Background(), &Config{
				Host:    tt.host,
				User:    testUser,
				SSHAuth: ir.SSHAuth{Password: testPassword},
				Bastion: tt.bastion,
			})
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A vsock address joins and splits as a TCP address does, and its
// known_hosts entry names the host vsock/<CID>.
func TestVsockHostKeyAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		host, port   string
		wantHostPort string
		wantKnown    string
	}{
		{name: "DefaultPort", host: "vsock/3", wantHostPort: "vsock/3:22", wantKnown: "vsock/3"},
		{name: "OtherPort", host: "vsock/3", port: "2222", wantHostPort: "vsock/3:2222", wantKnown: "[vsock/3]:2222"},
		{name: "OtherCID", host: "vsock/30", wantHostPort: "vsock/30:22", wantKnown: "vsock/30"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client, err := NewClient(context.Background(), &Config{
				Host:    tt.host,
				Port:    tt.port,
				User:    testUser,
				SSHAuth: ir.SSHAuth{Password: testPassword},
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantHostPort, client.hostPort)
			assert.Equal(t, tt.wantKnown, knownhosts.Normalize(client.hostPort))

			host, port, err := net.SplitHostPort(client.hostPort)
			require.NoError(t, err)
			assert.Equal(t, tt.host, host)
			assert.Equal(t, defaultIfEmpty(tt.port, "22"), port)
		})
	}
}
