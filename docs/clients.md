# Connecting to BeastDB

BeastDB is a server that speaks gRPC. Any language with gRPC support can use it by generating a client from [api/proto/beastdb.proto](../api/proto/beastdb.proto).

## The calls

`BeastDBService` is the client API:

| Call | What it does |
|---|---|
| `Get`, `Put`, `Delete` | One record. `Put` and `Delete` take an optional condition |
| `Scan` | Streams a key range, optionally filtered through a secondary index |
| `Watch` | Streams committed changes to a key range ([ADR 0010](adr/0010-change-feed.md)) |
| `BatchWrite` | Several writes that commit together or not at all, with optional conditions |
| `CreateCollection`, `ListCollections`, `DropCollection` | Named key prefixes ([ADR 0002](adr/0002-collections.md)) |
| `CreateIndex`, `ListIndexes`, `DropIndex` | Secondary indexes on a JSON field ([ADR 0006](adr/0006-secondary-indexes.md)). A ready `unique` index rejects duplicate indexable values with `ALREADY_EXISTS`; indexable puts are refused with `UNAVAILABLE` while it builds, and a failed index enforces nothing ([ADR 0011](adr/0011-unique-indexes.md)) |

`ReplicationService`, in the same file, is used between servers, not by applications.

Keys are unsigned 64-bit integers and values are bytes. Guarantees and limits are in [V1 semantics](v1-semantics.md).

## Token and TLS

- A server started with `-api-token` (or `BEASTDB_API_TOKEN`) expects the metadata `authorization: Bearer <token>` on every call.
- A server started with `-tls-cert` and `-tls-key` accepts TLS 1.3 only. With `-tls-ca` it also requires a client certificate.
- Without TLS the token travels in clear text. Use plaintext only on loopback or a private network you trust.

The raw gRPC examples further down connect in plaintext to a local server, and send a token if `BEASTDB_API_TOKEN` is set. Each is followed by the change needed for TLS. A server started with `-tls-ca` also needs the client's certificate and key, `client.pem` and `client.key` below.

## Official Go client

`github.com/ChromaBeast/beastdb/client` wraps the gRPC API. Connections use TLS 1.3 by default. Pass `client.WithInsecure()` for a plaintext server.

```go
c, err := client.Dial("db.example.com:50051",
	client.WithCAFile("ca.pem"), // and WithClientCertificate for mutual TLS
	client.WithToken(os.Getenv("BEASTDB_API_TOKEN")))
if err != nil {
	return err
}
defer c.Close()

if err := c.PutIf(ctx, 42, []byte("hello"), client.IfAbsent()); err != nil &&
	!errors.Is(err, client.ErrPreconditionFailed) {
	return err
}
value, err := c.Get(ctx, 42)
if err != nil {
	return err // errors.Is(err, client.ErrNotFound) if the key is missing
}
fmt.Println(string(value))

for rec, err := range c.Scan(ctx, client.ScanOptions{Start: 1, End: 100, Limit: 10}) {
	if err != nil {
		return err
	}
	fmt.Println(rec.Key, string(rec.Value))
}
```

`Dial` does not contact the server, so connection and token errors come from the first call.

### String IDs

`c.Named("users")` stores documents by string ID in an existing collection, with `Create`, `Put`, `Update`, `Get`, `Delete` and `List`.

- The key is `prefix<<56` plus 56 bits of SHA-256(id). If two IDs share a key, the second gets `client.ErrCollision` and nothing is overwritten.
- `List` returns documents in hash order, not ID order.
- The stored record is a JSON envelope: `{"id":"u1","value":{"age":30}}`, or `{"id":"u1","data":"<base64>"}` for a value that is not JSON. Whitespace around a JSON value is dropped.
- Secondary indexes see the envelope. To index the `age` field, create the index on `value.age`. Non-JSON values cannot be indexed.

```go
if _, err := c.CreateCollection(ctx, "users"); err != nil && !errors.Is(err, client.ErrAlreadyExists) {
	return err
}
users := c.Named("users")
if err := users.Create(ctx, "u1", []byte(`{"age":30}`)); err != nil {
	return err
}
err = c.CreateIndex(ctx, client.IndexSpec{Name: "users_age", Collection: "users", Field: "value.age", Type: client.IntIndex})
if errors.Is(err, client.ErrAlreadyExists) {
	// The name is taken: make sure it is this index and not another one.
	indexes, err := c.ListIndexes(ctx)
	if err != nil {
		return err
	}
	same := false
	for _, ix := range indexes {
		same = same || ix.Name == "users_age" && ix.Collection == "users" && ix.Field == "value.age" && ix.Type == client.IntIndex
	}
	if !same {
		return errors.New("index users_age has another definition")
	}
} else if err != nil {
	return err
}
// The index builds in the background: wait until it is ready.
for ready := false; !ready; {
	indexes, err := c.ListIndexes(ctx)
	if err != nil {
		return err
	}
	for _, ix := range indexes {
		ready = ready || ix.Name == "users_age" && ix.Ready
	}
	if !ready {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
for doc, err := range users.List(ctx, client.ListOptions{Filter: client.AtLeast("users_age", client.Int(18))}) {
	if err != nil {
		return err
	}
	fmt.Println(doc.ID, string(doc.Value))
}
```

### Testing your application

`client/clienttest` runs a real server in process on a temporary directory and shuts it down when the test ends:

```go
func TestSomething(t *testing.T) {
	c := clienttest.New(t)
	// use c
}
```

## Watching changes

`Watch` takes `start_key` and `end_key` (0 means no upper bound). The first event is empty and says the subscription is active: read after receiving it, then apply later events in order. If the stream ends with an error (`RESOURCE_EXHAUSTED` means the client read too slowly), subscribe and read again. Events can be as large as a batch, so raise the client's receive limit for large values. See [V1 semantics](v1-semantics.md) and [ADR 0010](adr/0010-change-feed.md).

```go
stream, err := client.Watch(ctx, &beastv1.WatchRequest{StartKey: 1, EndKey: 100})
if err != nil {
	log.Fatal(err)
}
// The first event is empty: the subscription is now active.
if _, err := stream.Recv(); err != nil {
	log.Fatal(err)
}
// Read the current state now, for example with Scan, so that nothing is missed.
// Then apply each later change on top of it.
for {
	event, err := stream.Recv()
	if err != nil {
		log.Fatal(err)
	}
	for _, c := range event.Changes {
		fmt.Println(event.Lsn, c.OpType, c.Key, len(c.Value))
	}
}
```

---

## Go without the client package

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

For TLS, add `"google.golang.org/grpc/credentials"` to the imports and replace the insecure credentials:

```go
creds, err := credentials.NewClientTLSFromFile("ca.pem", "")
if err != nil {
	log.Fatal(err)
}
conn, err := grpc.NewClient("localhost:50051", grpc.WithTransportCredentials(creds))
```

For mutual TLS, build `creds` from a `tls.Config` instead (`crypto/tls`, `crypto/x509`, `os`):

```go
pair, err := tls.LoadX509KeyPair("client.pem", "client.key")
if err != nil {
	log.Fatal(err)
}
ca, err := os.ReadFile("ca.pem")
if err != nil {
	log.Fatal(err)
}
roots := x509.NewCertPool()
if !roots.AppendCertsFromPEM(ca) {
	log.Fatal("no certificates in ca.pem")
}
creds := credentials.NewTLS(&tls.Config{
	MinVersion:   tls.VersionTLS13,
	RootCAs:      roots,
	Certificates: []tls.Certificate{pair},
})
```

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

For TLS, open the channel like this instead:

```python
def read(path):
    with open(path, "rb") as f:
        return f.read()

credentials = grpc.ssl_channel_credentials(
    root_certificates=read("ca.pem"),
    # Only for mutual TLS:
    private_key=read("client.key"),
    certificate_chain=read("client.pem"),
)
channel = grpc.secure_channel("localhost:50051", credentials)
```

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

For TLS, create the client with these credentials instead:

```javascript
const fs = require('fs');
const credentials = grpc.credentials.createSsl(
  fs.readFileSync('ca.pem'),
  // Only for mutual TLS:
  fs.readFileSync('client.key'),
  fs.readFileSync('client.pem'),
);
const client = new BeastDBService('localhost:50051', credentials);
```
