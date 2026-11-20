# ARTEX on Azure Container Apps

`main.bicep` provisions a Poland Central Container Apps environment, private PostgreSQL Flexible Server, private database DNS/VNet, Azure Files data/key shares, Log Analytics, a managed identity and an ACR Basic registry. The app uses HTTPS ingress on 8787 and managed-identity image pulls. Database credentials are a secure deployment parameter and Container Apps secret, never an output. The recording proxy is internal to the container.

Deploy foundation with `deployApplication=false`, build/push `artex:<imageTag>` to the output registry, then redeploy with `deployApplication=true`. Keep databasePassword stable across deployments; generate it into a mode-0600 parameter file outside the repository. Never commit or upload that file. Existing local workspace, provider credentials and database contents are not automatically copied to Azure.

The application runs one replica. Persistent custom skills are seeded without overwriting existing files under `/app/data/skills`; signing keys live separately under `/app/keys`. `ARTEX_TRAFFIC_JOURNAL_MODE=DELETE` selects SQLite rollback journaling for the network-mounted capture index; the normal local default remains WAL. This setting does not make SQLite a distributed database. Do not run overlapping revisions/server instances against the same capture files. Stop/pause active work and deactivate the old revision before upgrades that could overlap access. PostgreSQL contains accounts, sessions, engagement records, reports, discussion and attachment bytes.

Defaults are a 2-vCPU/4-GiB app, General Purpose D2ds_v5 PostgreSQL with 32 GiB storage and seven-day backups, and LRS file storage. Azure charges apply while these resources exist; student subscription region/quota policy still applies. Configure an LLM through the authenticated administration UI after deployment. Initial account setup requires the one-time token in container logs.

Validation:

```sh
bicep build infra/azure/main.bicep --outfile /tmp/artex-template.json
az deployment group validate --resource-group artex-poland \
  --template-file /tmp/artex-template.json --parameters @/secure/path/artex.parameters.private.json
```

After deployment, check `/api/health`, fresh login, membership isolation, report/provider readiness and persistence across a controlled restart. Do not claim report inference works until a configured provider successfully completes a generation.

This deployment uses the existing Azure for Students subscription with its native `subscriptionPolicies.spendingLimit` verified as `On`. No pay-as-you-go upgrade or spending-limit removal is authorized. Student credits can be consumed; when credits are exhausted or expire, Azure disables services. This is a credit-funded service with a hard spending stop, not a promise of perpetual free uptime. Azure budgets/alerts alone are not a hard stop.

Poland Central rejected both attempted Burstable B1ms and B2s PostgreSQL SKUs despite listing them in capabilities. The template uses General Purpose D2ds_v5 for the next provisioning attempt; this consumes credit faster. Keep the hard spending limit enabled.

## Local-data cutover

Revision `artex--0000010` (image `engfilter4-20261119-2130`) is active at
`https://artex.lemonbush-180acb0a.polandcentral.azurecontainerapps.io`.
Use these overrides when deploying another image:

- Database: `artex_local_20261119_165707_final`
- Data root: `/app/data/workspaces/local-20261119-165707` on the existing Azure Files share

Revision `artex--sync-20261119-165707` cut over to this workspace after the full
local-data migration on 2026-11-19 at 16:57 UTC. It carries all 9 local tasks
(IDs 1-9), 828 assets, 89,436 activity rows, 1,280 exploration
nodes and 2,346 edges; every nonterminal task is paused. All 15,886 required
task, transcript and skill files matched their SHA-256 digests, and all 55
table counts matched the source. The `dump_drive`, `analysis`, `noa`,
`traffic`, `hashcat` and `apk` directories were intentionally excluded and
remain only in the local copy and the backups below.

The earlier `loot-20261119-154426` release (`artex--0000008`) is rollback-only.
Its database `artex_local_20261119_154426` and data root
`/app/data/workspaces/local-20261119-154426` contain the earlier eight-task import.

The historical Azure dump in `backups/loot-20261119-154426/` contains
`okecie hotel` (id 2) and `Britannia hotel` (id 3). The later `szpital legnica`
label and task 9 assignment were migration changes. Recovery of the original
hotel engagements remains pending.

The global Tasks console filters by the header engagement selector using each
task's `engagement_id`. Switching engagement changes the visible task list;
new tasks still inherit the selected engagement. The same release overlays
live engine status on `/api/collab/engagements/<id>/tasks` and `/summary`
because pause/resume writes only the `paused` column while row `status`
stays stale, and it clears a task's quiet-mode fingerprint on resume.

Revisions `artex--0000009` and `artex--sync-20261119-165707` are deactivated.

Rollback archives remain in `backups/loot-20261119-154426/` locally and
`data/backups/loot-20261119-154426/` in Azure Files: `azure-before-local.dump`,
`azure-data-before-local.tar.gz`, `local-final.dump` and `local-data.tar`.
Second-migration archives are in `backups/sync-20261119-165707/` locally and
`data/backups/sync-20261119-165707/` in Azure Files: `azure-before-sync.dump`,
`final-local.dump`, `local-data.tar`, `local-skills.tar`,
`artifact-sha256.json`, `subset-verification.json` and `rollback.json`.
`artex_local_20261119_154426` and its workspace also remain intact.

The original Azure database and workspace remain intact. Rollback requires
stopping the current revision before restoring its predecessor, because the
capture files must never have overlapping writers. Do not delete local
`data/` or the PostgreSQL volume when stopping the local Compose stack.

Release checks: authenticated Azure Loot inventory, visible Loot tree and
controls, and `/api/health` succeeded. Local checks covered preview caps,
gzip row-scan limits, range downloads, filters, secret masking, and creating
an audited archive in a chosen folder. Loot regressions, Go build/vet and
the static frontend build passed.
