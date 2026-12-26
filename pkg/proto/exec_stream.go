// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

// CapabilityExecStream is advertised by agents that serve the fleet-exec
// channel: one command whose input and output are streamed, without the size
// and time limits of shell.exec. The channel is described in
// internal/transport/exec_stream.go. An agent without it refuses the channel
// type, so nothing runs there by mistake.
const CapabilityExecStream = "exec.stream"
