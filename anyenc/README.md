
## AnyEnc Binary Format

**AnyEnc** is a high-performance binary format used by **QuarryDB**. The format is designed to handle various data types, including raw binary, and allows direct byte-level comparisons via `bytes.Compare`. Its structure is similar to JSON. The Go library’s interface closely resembles that of `fastjson`, providing a high-performance, memory-efficient API.

### Data Format Structure

Each serialized item starts with a byte that defines its type. Supported data types and their corresponding byte identifiers:

- **0x01** — Null value
- **0x02** — Number (float64)
- **0x03** — String
- **0x04** — Boolean False
- **0x05** — Boolean True
- **0x06** — Array
- **0x07** — Object
- **0x08** — Binary data
- **0x09** — Compressed object (S2)
- **0x0A** — Vector (packed little-endian float32)
- **0x0B** — ObjectID (12-byte identifier)
- **0x0C** — DateTime (Unix-millisecond timestamp)

#### Serialization Details:

- **Null, True, False**: Represented by a single byte indicating the type (`0x01`, `0x05`, or `0x04`).
- **Number**: A type byte (`0x02`) followed by an 8-byte encoded number.
- **String**: A type byte (`0x03`), followed by the string data, terminated by `0x00`.
- **Array**: A type byte (`0x06`), followed by serialized elements, ending with `0x00`.
- **Object**: A type byte (`0x07`), followed by key-value pairs (key string terminated by `0x00`, followed by the value), and ending with `0x00` for both key and value.
