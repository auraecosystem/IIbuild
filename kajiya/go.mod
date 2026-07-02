module go.chromium.org/build/kajiya

go 1.26.4

require (
	cloud.google.com/go/longrunning v1.0.0
	github.com/google/go-cmp v0.7.0
	github.com/google/uuid v1.6.0
	github.com/hanwen/go-fuse/v2 v2.10.1
	github.com/hashicorp/go-immutable-radix/v2 v2.1.0
	github.com/klauspost/compress v1.18.7
	go.chromium.org/build/remote-apis v0.0.0-20260701055918-87f656256ec3
	golang.org/x/sync v0.20.0
	golang.org/x/sys v0.45.0
	google.golang.org/genproto/googleapis/bytestream v0.0.0-20260526163538-3dc84a4a5aaa
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa
	google.golang.org/grpc v1.82.0
	google.golang.org/protobuf v1.36.11
)

require (
	github.com/klauspost/cpuid/v2 v2.0.12 // indirect
	github.com/twmb/murmur3 v1.1.8 // indirect
	github.com/zeebo/blake3 v0.2.4 // indirect
)

require (
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	go.chromium.org/build/hashigo v0.0.0-00010101000000-000000000000
	golang.org/x/exp v0.0.0-20260312153236-7ab1446f8b90 // indirect
	golang.org/x/net v0.53.0 // indirect
	golang.org/x/text v0.36.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20260526163538-3dc84a4a5aaa // indirect
)

replace go.chromium.org/build/hashigo => ../hashigo
