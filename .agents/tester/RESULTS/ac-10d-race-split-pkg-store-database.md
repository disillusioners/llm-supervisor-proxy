# AC-10d -race (split) — pkg/store/database

HEAD: `44560cea4e0fe526b28b6f5fc6ef986893cb9e29` · parts=3 · total top-level tests=268 · **fails=0 races=0**

Method: whole-package `-race` exceeded the 240s inner cap with no failure/hang (cumulative runtime), so the package was split into 3 name-scoped chunks, each run with `-race -timeout=240s` inside `timeout 300`.

```
chunk=1 tests=90 exit=0 wall=162s fails=0 races=0
chunk=2 tests=90 exit=0 wall=80s fails=0 races=0
chunk=3 tests=88 exit=0 wall=122s fails=0 races=0
```

Raw logs: `/tmp/lpw-p3/race/race-split-pkg-store-database-*.log`
