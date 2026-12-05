# lite-rpc for integrators

lite-rpc is how a program on the network talks to the interface processes of an openccu-lite system (BidCos-RF,
HmIP-RF, BidCos-Wired, VirtualDevices, an addon's own interface): their XML-RPC methods over the system's web port with
the API's own credentials, and their events as a stream the client opens instead of a callback server it would have to
run. This page is the short guide; every route, field and limit is in the [system API](system-api.md) (*`/api/rpc/v1`
— lite-rpc*), the methods and the scope each needs are in [lite-rpc-methods.json](lite-rpc-methods.json), and the
machine-readable descriptions are [openapi.json](openapi.json) and [asyncapi.json](asyncapi.json).

## What is different from a classic CCU

| On a classic CCU | On openccu-lite |
| --- | --- |
| A client connects to the interface process's port (2001, 2010, …) | The ports are not reachable from the network. Calls go to `/api/rpc/v1/xmlrpc/<interface>` or `/api/rpc/v1/json/<interface>` on the web port |
| No credential, or the firewall's address list | An API token (`Authorization: Bearer olt_…`, or as the basic-auth password) with the scope the method needs |
| `init(url, id)` registers a callback server at the client | **`init` is refused** (fault `-1`). The client opens the event stream: `GET /api/rpc/v1/events` (server-sent events) or `/api/rpc/v1/events/ws` (WebSocket) |
| Every client sees what the interface process says | The same, with one addition: a service message suppressed by a rule of the system's is masked for lite-rpc's clients (below) |

## Calls

- `GET /api/rpc/v1/interfaces` lists the interfaces the system runs and whether each process answers.
- `POST /api/rpc/v1/xmlrpc/<interface>`: one XML-RPC call, the answer in UTF-8. A refusal is a fault with code `-1`.
- `POST /api/rpc/v1/json/<interface>`: the same as JSON-RPC 2.0; a batch (an array of requests) is the multicall
  equivalent. A process's fault keeps its code.
- **Scopes:** reads need `rpc:read`; `setValue`, `putParamset(…, "VALUES")` and `reportValueUsage` `rpc:operate`;
  paramsets, links, install mode, metadata, teams and `suppressServiceMessages` `rpc:configure`; deleting, re-keying,
  firmware and restore `rpc:admin`. A method the table does not know needs `rpc:admin`. A `system.multicall` is checked
  per inner call.
- **Types in JSON-RPC:** `i4`/`int`/`double` are numbers (an integral number is sent as `i4`; write
  `{"double": 1}` for a `FLOAT` datapoint that must get a double), `boolean` is a bool, `dateTime.iso8601` an RFC 3339
  string, `base64` is `{"base64": "…"}`, structs are objects and arrays are arrays.
- A process that does not answer is `503 down` with the interface named (`-32000` in JSON-RPC).

## Events

- The stream sends `hello` first, then `event`, `state`, `interface`, the device list changes (`newDevices`,
  `deleteDevices`, `updateDevice`, `replaceDevice`, `readdedDevice`) and `firmware`.
- Every message has an id. A client that reconnects passes the last one it saw (`Last-Event-ID`, or
  `last_event_id=` on the WebSocket) and gets what it missed from a buffer of five minutes or 5,000 events; `resync`
  says when that was not possible, and the client then reads its state again.
- Filters: `interface=`, `address=` (a device matches its channels), `key=`, `type=`.
- `GET /api/rpc/v1/state` answers the last value of the datapoints the system keeps, with the stream position to
  resume from - the way to seed a client without reading devices over the air.

## Suppressed service messages

A service message (`UNREACH`, `LOWBAT`, `CONFIG_PENDING`, …) can be suppressed on the system's Status page, or by a
client with the two methods below.

- **`suppressServiceMessages(channelAddress, parameter, suppress)`** (`rpc:configure`): `parameter` is a parameter of
  the channel's `VALUES` with the service flag, or `""` for all of them; `suppress` is `true` or `false`.
- **`getSuppressedServiceMessages(channelAddress)`** (`rpc:read`): the names suppressed for the channel.

Both exist on every interface except an addon's own, and `system.listMethods` names them. Where the interface process
has the methods itself (the HmIP interface) the calls are forwarded and the process keeps the suppression; elsewhere
the system keeps it as a rule in its metadata store. Either way **a suppressed message's datapoint reads as the value
without the message through lite-rpc**: `getValue`, `getParamset(…, "VALUES")`, `getServiceMessages`, the event
streams and `/state`. A rule on `X` covers `STICKY_X`.

Two things a client should know:

- With a rule, the system still knows the real state and shows it on the Status page under *Suppressed*. With the
  interface's own suppression nobody does - the process reports the state to no one.
- A program that does not use lite-rpc but talks to an interface process on its own port sees a rule's message
  unchanged; only the interface's own suppression reaches it.

"Until the message is gone by itself" and "every message of a device" are offered by the system API
(`POST /api/system/v1/service-messages/suppress`), not by the two methods.
