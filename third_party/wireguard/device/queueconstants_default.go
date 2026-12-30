//go:build !android && !ios && !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2017-2025 WireGuard LLC. All Rights Reserved.
 */

package device

// openqiara: upstream's values for iOS, whose limits are the camera's: 128 MB
// for everything. By default a message takes 64 kB, and nothing bounds their
// number: a flood of false handshakes would have been enough to run out.
const (
	QueueStagedSize                   = 128
	QueueOutboundSize                 = 1024
	QueueInboundSize                  = 1024
	QueueHandshakeSize                = 1024
	MaxSegmentSize                    = 1700
	PreallocatedBuffersPerPool uint32 = 1024 // at most, in fact
)
