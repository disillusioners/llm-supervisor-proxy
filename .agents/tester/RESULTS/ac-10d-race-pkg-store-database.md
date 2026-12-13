# AC-10d -race — pkg/store/database

HEAD: `d9e1397f3a71d58e93bd37b21561b4aa5a70e527` · Exit: 1 · wall: 249s · DATA RACE lines: 0
Command: `timeout 300 env HOME=/tmp/lpw-p3/race-pkg-store-database-home go test -race -count=1 -timeout=240s ./pkg/store/database/...`

```
FAIL	github.com/disillusioners/llm-supervisor-proxy/pkg/store/database	240.098s
```

Raw log: `/tmp/lpw-p3/race/race-pkg-store-database.log`
