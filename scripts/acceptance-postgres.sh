#!/usr/bin/env bash
# Run the shared server/client contracts against a disposable PostgreSQL 16 Unix socket.
set -euo pipefail
: "${FILECLOUD_TEST_POSTGRES_SOCKET:?set to an isolated PostgreSQL test socket with a postgres role allowed to create databases}"
[[ -S "$FILECLOUD_TEST_POSTGRES_SOCKET/.s.PGSQL.5432" ]]
go test -count=1 -timeout=10m ./internal/storage -run '^Test(Postgres|MetadataLifecycle|MetadataTransfer|VerifiedLoginDuringPasswordChange|CanonicalUsernamesAreUnique|LibraryPersistenceIsolationAndStableOrdering|UpdateLibraryHeadUsesAtomicCompareAndSwap|PublishHeadNotifiesOnlyAfterSuccessfulCommit|RetentionPreviewAndSweepExpiredPublishedBlocks|OnlineGCDiscardsStalePlanOnPublication|DeleteTrashAtomicallyScopesRecordsAndCascadesArchives)'
go test -count=1 ./internal/serverapp -run '^Test(OwnershipLossAbortsRequestsDuringGracefulShutdown|MetadataMigrateCommandRoutingAndRedaction|PostgresMetadataMigrateCommand)$'
go test -count=1 -timeout=10m ./internal/library -run '^Test(ObjectPUTRollsBudgetAcrossRestartWithoutChargingReplays|HeadChangesWakesOnNativeWebAndDAVPublications)$'
go test -count=1 -timeout=10m ./internal/webconsole -run '^Test(DAVOfficeSave|DAVChangesDuringUpload|DAVCredentialsAndLockLifecycle|AccountSecurityTOTPAcrossWebAPIAndWebDAV)$'
go test -count=1 -timeout=10m ./internal/clientapp -run '^Test(LibrarySyncResolvesLostCASResponse|LibraryRestoreConfirmPublishesFileRestoreAndConverges)$'
