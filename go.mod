module sitia.nu/airgap

go 1.25.0

toolchain go1.25.12

require (
	github.com/RoaringBitmap/roaring v1.9.4
	github.com/google/uuid v1.6.0
	github.com/twmb/franz-go v1.21.7
)

require github.com/twmb/franz-go/pkg/kmsg v1.13.1

require github.com/cloudflare/circl v1.6.5 // indirect

require golang.org/x/term v0.45.0

require (
	github.com/bits-and-blooms/bitset v1.12.0 // indirect
	github.com/mschoch/smat v0.2.0 // indirect
	github.com/stretchr/testify v1.11.1 // indirect
	golang.org/x/sync v0.13.0
)

require (
	github.com/klauspost/compress v1.20.2 // indirect
	github.com/pierrec/lz4/v4 v4.1.26 // indirect
	golang.org/x/crypto v0.54.0
	golang.org/x/net v0.57.0
	golang.org/x/sys v0.47.0
)
