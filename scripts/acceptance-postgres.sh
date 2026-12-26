#!/usr/bin/env bash
# Run the shared contracts against a disposable PostgreSQL 16 Unix socket.
# Set FILECLOUD_TEST_POSTGRES_TCP to that server's host:port with TLS off for the TCP CLI contract.
set -euo pipefail
: "${FILECLOUD_TEST_POSTGRES_SOCKET:?set to an isolated PostgreSQL test socket with a postgres role allowed to create databases}"
[[ -S "$FILECLOUD_TEST_POSTGRES_SOCKET/.s.PGSQL.5432" ]]
# This is the counterpart of the platform matrix's reserved TestPostgres group.
go test -count=1 -timeout=10m ./... -run '^TestPostgres'
go test -count=1 -timeout=10m ./internal/storage -run '^Test(ParsePostgresConfig|LoadPostgresConfig|MetadataLifecycle|MetadataTransfer|VerifiedLoginDuringPasswordChange|CanonicalUsernamesAreUnique|LibraryPersistenceIsolationAndStableOrdering|UpdateLibraryHeadUsesAtomicCompareAndSwap|PublishHeadNotifiesOnlyAfterSuccessfulCommit|RetentionPreviewAndSweepExpiredPublishedBlocks|OnlineGCDiscardsStalePlanOnPublication|DeletedLibrarySurvivesUntilDeadline|OnlineGCResumesExpiredLibraryAfterRestart|DeleteTrashAtomicallyScopesRecordsAndCascadesArchives|RestoreVersionRecordsRollsBackStaleSelection)'
go test -count=1 ./internal/serverapp -run '^Test(OwnershipLossAbortsRequestsDuringGracefulShutdown|MetadataMigrateCommandRoutingAndRedaction)$'
go test -count=1 -timeout=10m ./internal/library -run '^Test(ObjectPUTRollsBudgetAcrossRestartWithoutChargingReplays|HeadChangesWakesOnNativeWebAndDAVPublications|RestoreSelectedTrashAPIVersions)$'
go test -count=1 -timeout=10m ./internal/webconsole -run '^Test(DAVOfficeSave|DAVChangesDuringUpload|DAVCredentialsAndLockLifecycle|AccountSecurityTOTPAcrossWebAPIAndWebDAV|RestoreSelectedTrashMixedAndConflict|WebUploadOnlyPublishesCompleteVerifiedFiles|WebUploadConflictsLocksAndHistory|WebUploadRequiresSameOriginAndBlockDigest|WebUploadResumesWithFreshProofs|WebUploadReuseRequiresContentAndScope|WebFileActionsAtomic|WebFolderUploadAndArchive|WebFileSelectionAcrossPages|WorkspacePublicSnapshotAndRevocation|WorkspaceDiscovery|WorkspaceLinkExpiry|WorkspaceLegacyLinkRenewal|WorkspaceLinksDoNotFollowRecreatedPaths|WorkspaceCollectionOnlyAddsFiles|WorkspaceLibraryRecoveryAndMarks|WorkspaceSessionRevocation)$'
go test -count=1 -timeout=10m ./internal/clientapp -run '^Test(LibrarySyncResolvesLostCASResponse|LibraryRestoreConfirmPublishesFileRestoreAndConverges|SyncProgressCountsTransferredFiles|SyncProgressCompletesDuplicateDownloads|SyncRecoveryAfterLibraryDeletionDuringPublish)$'
