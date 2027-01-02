# wireguard-go b3bc704ef0ee, patched for openqiara

Upstream: https://git.zx2c4.com/wireguard-go (MIT, see LICENSE), version
v0.0.0-20261024220952-b3bc704ef0ee. Used through a `replace` in openqiara's
go.mod.

Only what the camera uses is here: Linux, without the tests nor the command.
What memory it may take is fixed at build time upstream, hence this copy.

Changes, each marked `openqiara` in the code:
- `device/queueconstants_default.go`: messages of 1700 bytes, 1024 at most,
  upstream's values for iOS.
- `conn/conn.go`: 16 messages read at once instead of 128.
- `conn/features_linux.go`: no UDP offload, which glues messages together.

To update: copy the same directories over, apply these three changes again.
