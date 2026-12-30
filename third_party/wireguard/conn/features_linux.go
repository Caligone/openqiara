/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2017-2025 WireGuard LLC. All Rights Reserved.
 */

package conn

import "net"

// openqiara: never. The kernel would hand over messages glued together, larger
// than MaxSegmentSize; the camera's, 4.9, does not know how to anyway.
func supportsUDPOffload(*net.UDPConn) (txOffload, rxOffload bool) { return false, false }
