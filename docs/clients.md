# Connecting to BeastDB

BeastDB is a server that speaks gRPC. Any language with gRPC support can use it by generating a client from [api/proto/beastdb.proto](../api/proto/beastdb.proto).

## The calls

`BeastDBService` is the client API:

| Call | What it does |
|---|---|
| `Get`, `Put`, `Delete` | One record. `Put` and `Delete` take an optional condition |
| `Scan` | Streams a key range, optionally filtered through a secondary index |
| `BatchWrite` | Several writes that commit together or not at all, with optional conditions |
| `CreateCollection`, `ListCollections`, `DropCollection` | Named key prefixes ([ADR 0002](adr/0002-collections.md)) |
| `CreateIndex`, `ListIndexes`, `DropIndex` | Secondary indexes on a JSON field ([ADR 0006](adr/0006-secondary-indexes.md)) |

`ReplicationService`, in the same file, is used between servers, not by applications.

Keys are unsigned 64-bit integers and values are bytes. Guarantees and limits are in [V1 semantics](v1-semantics.md).

## Token and TLS

- A server started with `-api-token` (or `BEASTDB_API_TOKEN`) expects the metadata `authorization: Bearer <token>` on every call.
- A server started with `-tls-cert` and `-tls-key` accepts TLS 1.3 only. With `-tls-ca` it also requires a client certificate.
- Without TLS the token travels in clear text. Use plaintext only on loopback or a private network you trust.

The examples below connect in plaintext to a local server, and send a token if `BEASTDB_API_TOKEN` is set.

## Go

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

func main() {
	conn, err := grpc.NewClient("localhost:50051",
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	client := beastv1.NewBeastDBServiceClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if token := os.Getenv("BEASTDB_API_TOKEN"); token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	}

	if _, err := client.Put(ctx, &beastv1.PutRequest{Key: 42, Value: []byte("from Go")}); err != nil {
		log.Fatal(err)
	}
	res, err := client.Get(ctx, &beastv1.GetRequest{Key: 42})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("found=%v value=%s\n", res.Found, res.Value)
}
```

For TLS, replace the insecure credentials with `credentials.NewClientTLSFromFile("ca.pem", "")` from `google.golang.org/grpc/credentials`.

## Python

```bash
pip install grpcio grpcio-tools
```

```bash
python -m grpc_tools.protoc -Iapi/proto --python_out=. --grpc_python_out=. api/proto/beastdb.proto
```

```python
import os

import grpc

import beastdb_pb2
import beastdb_pb2_grpc

token = os.environ.get("BEASTDB_API_TOKEN")
metadata = [("authorization", f"Bearer {token}")] if token else []

with grpc.insecure_channel("localhost:50051") as channel:
    client = beastdb_pb2_grpc.BeastDBServiceStub(channel)

    client.Put(beastdb_pb2.PutRequest(key=42, value=b"from Python"), metadata=metadata)

    res = client.Get(beastdb_pb2.GetRequest(key=42), metadata=metadata)
    if res.found:
        print(res.key, res.value.decode())

    scan = beastdb_pb2.ScanRequest(start_key=1, end_key=100)
    for record in client.Scan(scan, metadata=metadata):
        print(record.key, record.value)
```

For TLS, use `grpc.secure_channel(address, grpc.ssl_channel_credentials(open("ca.pem", "rb").read()))`.

## Node.js

```bash
npm install @grpc/grpc-js @grpc/proto-loader
```

```javascript
const grpc = require('@grpc/grpc-js');
const protoLoader = require('@grpc/proto-loader');

const definition = protoLoader.loadSync('api/proto/beastdb.proto', {
  keepCase: true,
  longs: String, // 64-bit keys do not fit in a JavaScript number
  defaults: true,
  oneofs: true,
});
const { BeastDBService } = grpc.loadPackageDefinition(definition).beastdb.v1;
const client = new BeastDBService('localhost:50051', grpc.credentials.createInsecure());

const metadata = new grpc.Metadata();
if (process.env.BEASTDB_API_TOKEN) {
  metadata.set('authorization', `Bearer ${process.env.BEASTDB_API_TOKEN}`);
}

client.Put({ key: '42', value: Buffer.from('from Node.js') }, metadata, (putError) => {
  if (putError) throw putError;
  client.Get({ key: '42' }, metadata, (getError, res) => {
    if (getError) throw getError;
    if (res.found) console.log(res.key, res.value.toString());
  });
});
```

For TLS, use `grpc.credentials.createSsl(require('fs').readFileSync('ca.pem'))`.
