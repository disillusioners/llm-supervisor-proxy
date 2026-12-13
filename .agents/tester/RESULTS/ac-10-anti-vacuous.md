# AC-10 anti-vacuity (corrected — targeted verbose runs)

HEAD: `df1bcc6339238f791958f88a74d7952e009b9438` · added Go test funcs: 82 · **ok=80 miss=2**

Method: the committed full-suite logs are non-verbose (package `ok` lines only), so each added test function was executed in a targeted `go test -v -run '^(name|...)$'` per owning package; every name must appear as a literal `--- PASS: <name>`.

```
TestLFLAT_Parked_DebugLineUnderLogLevelDebug
TestMigration037_PGForward
```

Raw logs: `/tmp/lpw-p3/av2/*.log`
