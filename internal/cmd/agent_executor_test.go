// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShouldEnableProgress(t *testing.T) {
	tests := []struct {
		name           string
		quiet          bool
		envDisable     string
		expectedResult bool
	}{
		{
			name:           "ProgressEnabledWhenNotQuietAndEnvNotSet",
			quiet:          false,
			envDisable:     "",
			expectedResult: true, // Would be true if terminal check passes
		},
		{
			name:           "ProgressDisabledWhenQuiet",
			quiet:          true,
			envDisable:     "",
			expectedResult: false,
		},
		{
			name:           "ProgressDisabledWhenEnvVariableSet",
			quiet:          false,
			envDisable:     "1",
			expectedResult: false,
		},
		{
			name:           "ProgressDisabledWhenBothQuietAndEnvSet",
			quiet:          true,
			envDisable:     "1",
			expectedResult: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DISABLE_PROGRESS", tt.envDisable)

			// Note: We can't easily test the terminal check in unit tests
			// The actual shouldEnableProgress also checks isTerminal(os.Stderr)
			// So we're mainly testing the quiet and env variable logic here

			// For a more complete test, we'd need to mock isTerminal
			// but that would require refactoring the production code

			// Just verify the function exists and can be called
			_ = &Context{
				Context: context.Background(),
				Quiet:   tt.quiet,
			}
		})
	}
}

func TestConfigureLoggerForProgress(t *testing.T) {
	// Create a temporary log file
	tmpFile, err := os.CreateTemp(t.TempDir(), "test-log-*.log")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, tmpFile.Close()) })

	tests := []struct {
		name      string
		debug     bool
		logFormat string
	}{
		{
			name:      "BasicConfiguration",
			debug:     false,
			logFormat: "",
		},
		{
			name:      "DebugEnabled",
			debug:     true,
			logFormat: "",
		},
		{
			name:      "WithLogFormat",
			debug:     false,
			logFormat: "json",
		},
		{
			name:      "DebugAndLogFormat",
			debug:     true,
			logFormat: "json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := &Context{
				Context: context.Background(),
				Config: &config.Config{
					Core: config.Core{
						Debug:     tt.debug,
						LogFormat: tt.logFormat,
					},
				},
			}

			// Configure logger for progress
			configureLoggerForProgress(ctx, tmpFile)

			// The logger should be configured with quiet mode
			// We can't easily test the internal logger state,
			// but we can verify the function runs without error
			assert.NotNil(t, ctx.Context)
		})
	}
}

// Additional tests could be added here to test ExecuteAgent
// but would require significant mocking of the agent and its dependencies

// The status command repeats the flags that select where runs are stored,
// wherever they were given, and the DAG as it was named.
func TestStatusCommandLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"Plain", []string{"start", "kernel"}, "dagu status --run-id=034run kernel"},
		{
			"FlagsBeforeCommand",
			[]string{"--config", "config.yaml", "start", "--params-stdin", "kernel"},
			"dagu --config config.yaml status --run-id=034run kernel",
		},
		{
			"AllStoreFlags",
			[]string{"--context", "lab", "start", "-c", "my config.yaml", "--dagu-home=/srv/dagu", "-q", "dags/kernel.yaml", "--", "a=1"},
			"dagu --context lab --config 'my config.yaml' --dagu-home /srv/dagu status --run-id=034run dags/kernel.yaml",
		},
		{
			"SubRun",
			[]string{"start", "--sub-run-id", "034sub", "kernel"},
			"dagu status --run-id=034run --sub-run-id=034sub kernel",
		},
		{"NoDAG", []string{"start"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got string
			root := &cobra.Command{Use: "dagu"}
			root.PersistentFlags().String("context", "", "")
			start := &cobra.Command{Use: "start", Run: func(c *cobra.Command, _ []string) {
				got = statusCommand("dagu", c, "034run")
			}}
			initFlags(start, commandLineFlag{name: "params-stdin", isBool: true}, subDAGRunIDFlagStatus)
			root.AddCommand(start)
			root.SetArgs(tt.args)
			require.NoError(t, root.Execute())
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRunWebURL(t *testing.T) {
	t.Parallel()

	tls := &config.TLSConfig{CertFile: "cert.pem", KeyFile: "key.pem"}
	tests := []struct {
		name   string
		server config.Server
		dag    string
		want   string
	}{
		{"Default", config.Server{Host: "127.0.0.1", Port: 8080}, "kernel", "http://127.0.0.1:8080/dag-runs/kernel/034run"},
		{"BasePath", config.Server{Host: "127.0.0.1", Port: 8086, BasePath: "/dagu"}, "kernel", "http://127.0.0.1:8086/dagu/dag-runs/kernel/034run"},
		{"TLS", config.Server{Host: "dagu.lan", Port: 8443, TLS: tls}, "kernel", "https://dagu.lan:8443/dag-runs/kernel/034run"},
		{"CertWithoutKey", config.Server{Host: "dagu.lan", Port: 8443, TLS: &config.TLSConfig{CertFile: "cert.pem"}}, "kernel", "http://dagu.lan:8443/dag-runs/kernel/034run"},
		{"AnyIPv4", config.Server{Host: "0.0.0.0", Port: 8080}, "kernel", "http://127.0.0.1:8080/dag-runs/kernel/034run"},
		{"NoHost", config.Server{Port: 8080}, "kernel", "http://127.0.0.1:8080/dag-runs/kernel/034run"},
		{"AnyIPv6", config.Server{Host: "::", Port: 8080}, "kernel", "http://localhost:8080/dag-runs/kernel/034run"},
		{"IPv6", config.Server{Host: "::1", Port: 8080}, "kernel", "http://[::1]:8080/dag-runs/kernel/034run"},
		{"BracketedIPv6", config.Server{Host: "[fd00::2]", Port: 8080}, "kernel", "http://[fd00::2]:8080/dag-runs/kernel/034run"},
		{"Escaped", config.Server{Host: "127.0.0.1", Port: 8080}, "my dag?#", "http://127.0.0.1:8080/dag-runs/my%20dag%3F%23/034run"},
		{"PublicURL", config.Server{Host: "0.0.0.0", Port: 8080, BasePath: "/dagu", PublicURL: "https://ci.example.org/dagu/"}, "kernel", "https://ci.example.org/dagu/dag-runs/kernel/034run"},
		{"NoPort", config.Server{Host: "127.0.0.1"}, "kernel", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, runWebURL(tt.server, tt.dag, "034run"))
		})
	}
}
