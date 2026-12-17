| # | Query | Mutation | Result | Caught by |
|---|---|---|---|---|
| M01 | RenewLease | renew ignores the attempt fence | KILLED | TestConcurrency_ReclaimUnderSameWorkerFencesOldAttempt, TestFencing_ForgedTokenIsRejected (3 subtests) |
| M02 | RenewLease | renew ignores the owner fence | KILLED | TestFencing_ForgedTokenIsRejected (2 subtests) |
| M03 | RenewLease | renew can revive an expired lease | KILLED | TestMatrix, TestWorker_SuccessAfterLeaseLoss (4 subtests) |
| M04 | MarkProcessed | mark-processed ignores the attempt fence | KILLED | TestConcurrency_ReclaimUnderSameWorkerFencesOldAttempt, TestFencing_ForgedTokenIsRejected (5 subtests) |
| M05 | MarkProcessed | mark-processed ignores the owner fence | KILLED | TestConcurrency_SweepVersusLateFinalize, TestFencing_ForgedTokenIsRejected, TestMatrix (7 subtests) |
| M06 | MarkProcessed | mark-processed refuses an expired lease | KILLED | TestMatrix, TestWorker_SuccessAfterLeaseLoss (4 subtests) |
| M07 | RecordFailure | fail ignores the attempt fence | KILLED | TestConcurrency_ReclaimUnderSameWorkerFencesOldAttempt, TestFencing_ForgedTokenIsRejected (10 subtests) |
| M08 | RecordFailure | fail ignores the owner fence | KILLED | TestFencing_ForgedTokenIsRejected, TestMatrix (14 subtests) |
| M09 | RecordFailure | fail never dead-letters on exhausted attempts | KILLED | TestMatrix, TestWorker_ExhaustedAttemptsDeadLetter (3 subtests) |
| M10 | RecordFailure | fail ignores the retry delay | KILLED | TestMatrix (3 subtests) |
| M11 | ReleaseLeaseBatch | release ignores the attempt fence | KILLED | TestConcurrency_ReclaimUnderSameWorkerFencesOldAttempt, TestFencing_ForgedTokenIsRejected (5 subtests) |
| M12 | ReleaseLeaseBatch | release ignores the owner fence | KILLED | TestFencing_ForgedTokenIsRejected, TestMatrix (7 subtests) |
| M13 | ReleaseLeaseBatch | release does not refund the attempt | KILLED | TestMatrix, TestWorker_ShutdownBetweenClaimAndDispatchReleasesLeases (5 subtests) |
| M14 | ClaimPending | claim does not increment attempts (no fencing token) | KILLED | TestConcurrency_ClaimIsExclusive, TestConcurrency_ReclaimUnderSameWorkerFencesOldAttempt, TestHarness_RepositoryClaim, TestMatrix, +17 more (8 subtests) |
| M15 | ClaimPending | claim ignores exhausted attempts | KILLED | TestConcurrency_ClaimersRaceSweepAndJanitor, TestMatrix, TestPlan_ClaimWithUnhandledTypeBacklog, TestPlans_UseIntendedIndexes (4 subtests) |
| M16 | ClaimPending | claim ignores the event-type filter | KILLED | TestConcurrency_ClaimRespectsTypeFilters, TestHarness_RepositoryClaim, TestPlan_ClaimWithUnhandledTypeBacklog, TestWorker_LeavesUnregisteredTypesAlone |
| M17 | ClaimPending | claim waits on locked rows (no SKIP LOCKED) | ERROR | pattern "SKIP LOCKED\\)" matched 2 times in OutboxEventClaimPending, want exactly 1 (did the query change?) |
| M18 | ClaimPending | claim drops the FIFO ordering | KILLED | TestPlan_ClaimWithUnhandledTypeBacklog, TestPlans_UseIntendedIndexes (2 subtests) |
| M19 | DeadLetterExpiredExhausted | sweep also takes live final attempts | KILLED | TestMatrix (2 subtests) |
| M20 | DeadLetterExpiredExhausted | sweep ignores the exhaustion condition | KILLED | TestConcurrency_ClaimersRaceSweepAndJanitor, TestMatrix, TestPlans_UseIntendedIndexes, TestWorker_ClaimErrorsAreRetriedOnNextPoll, +7 more (4 subtests) |
| M21 | DeadLetterExpiredExhausted | sweep waits on locked rows (no SKIP LOCKED) | SURVIVED |  |
| M22 | DeleteProcessedBatch | purge ignores the processed retention | KILLED | TestConcurrency_ClaimersRaceSweepAndJanitor, TestJanitor_Sweep_DeletesOnlyExpiredTerminalRows, TestMatrix_Delete (2 subtests) |
| M23 | DeleteDeadLetteredBatch | purge ignores the dead-letter retention | KILLED | TestConcurrency_ClaimersRaceSweepAndJanitor, TestJanitor_Sweep_DeletesOnlyExpiredTerminalRows, TestMatrix_Delete (2 subtests) |
| M24 | DeleteProcessedBatch | purge waits on locked rows (no SKIP LOCKED) | KILLED | TestConcurrency_LockedRowsAreSkippedNotWaitedOn |

22 of 24 mutants killed. Survivors: M21. Errors: M17.
