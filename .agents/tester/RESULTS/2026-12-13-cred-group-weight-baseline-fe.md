# Phase-0 FE baseline — credential-group internal shares

Base commit: `58fbbcba82af2f2190fae83e7fb71a398488948c` · Worktree: `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-base-58fbbcba` · node `v24.23.0` · npm `11.21.3`
FE manifest/lockfile delta base..HEAD: `EMPTY`

## tsc --noEmit

Command: `timeout 240 npx --no-install tsc --noEmit` (from pkg/ui/frontend)
Exit: 2 · wall: 14s · total `error TS` lines: 18 · files: 9

```
      6 src/components/config/ModelsTab.tsx
      5 src/components/SettingsPage.tsx
      1 src/utils/helpers.ts
      1 src/components/usage/UsageChart.tsx
      1 src/components/usage/ModelUsageChart.tsx
      1 src/components/mcp/MCPServersTab.tsx
      1 src/components/config/ModelForm.tsx
      1 src/components/config/CredentialsTab.tsx
      1 src/components/EventLog.tsx
```

## vitest

Command: `timeout 300 npx vitest run` · Exit: 0 · wall: 20s

```
 Test Files  60 passed (60)
      Tests  605 passed (605)
```

Test files on disk (`find src -name '*.test.ts*' | wc -l`): **60**

## BASELINE TO DIFF AGAINST

- tsc: total errors **18** across **9** files (per-file table above; plan's expected 18/9 must be VERIFIED, not trusted)
- FE test files: **60** (plan expected 60)
- vitest: see summary block (files/tests counts); any later failure is net-new

Raw logs: `/tmp/lpw-p3/base/tsc.log`, `/tmp/lpw-p3/base/vitest.log`
