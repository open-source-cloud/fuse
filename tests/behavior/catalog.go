package main

// promise is something Fuse tells its users that it does. The tests named here fail when it stops
// being true. A name stands for the test and everything below it. A promise without a test stays in
// the list with the reason in missing, so that the summary of each CI run shows the gap.
type promise struct {
	text    string
	tests   []string
	missing string
}

type area struct {
	name     string
	promises []promise
}

var catalog = []area{
	{"When something breaks", []promise{
		{text: "The database goes away for 5 seconds or for 45: no accepted run is lost, and no step goes on before the one before it is stored",
			tests: []string{"TestFault_databaseAway_noRunIsLostAndNoStepGoesOnUnsaved"}},
		{text: "A replica is killed again and again under load: every accepted run ends once, as it should",
			tests: []string{"TestLoad_everyAcceptedWorkflowEndsAsItShould"}},
		{text: "A replica is killed inside or after a loop: every item is done, and those that ended are not done again",
			tests: []string{"TestRestart_nodeKilledInsideALoop_everyItemIsStillDone", "TestRestart_nodeKilledAfterALoop_theLoopIsNotRepeated"}},
		{text: "A replica is killed during a sleep, a question to a person, or right after it accepted a run: the run goes on",
			tests: []string{"TestRestart_nodeKilledDuringASleep_theRestRunsOnce", "TestRestart_nodeKilledWhileAPersonDecides_theAnswerCounts", "TestRestart_nodeKilledRightAfterTheAnswer_theRunIsNotLost"}},
		{text: "A run stopped at any point of any workflow ends as if nothing had happened (fuzz)",
			tests: []string{"FuzzResume_stoppedAnywhere_endsAsIfNothingHappened"}},
		{text: "A step keeps its key when it runs again, so that a payment is not made twice",
			tests: []string{"TestStepKey_IsTheExecutionID", "TestStepKey_StaysWhenSomebodyRetriesTheStep", "TestStepKey_OfALoopComesFromThePlaceInTheList"}},
		{text: "A run whose history is gone from the bucket can be cancelled",
			tests: []string{"TestRestart_historyGoneFromTheBucket_canBeCancelled"}},
		{text: "The bucket goes away while runs work, and comes back", missing: "only the database is taken away"},
		{text: "The disk is full, or the clock of a replica jumps", missing: "not tested"},
	}},
	{"Upgrades", []promise{
		{text: "Replicas are replaced one by one by the new version, and back: every run ends",
			tests: []string{"TestUpgrade_replicasReplacedOneByOne_everyRunEnds"}},
		{text: "An upgrade while AI agents or an undo run", missing: "the upgrade test runs HTTP steps and sleeps"},
	}},
	{"Memory and hostile input", []promise{
		{text: "Requests made to fill the memory are refused, and the engine goes on",
			tests: []string{"TestE2E_limits_requestsMadeToFillTheMemory_areRefused"}},
		{text: "A workflow that starts itself without end stops",
			tests: []string{"TestE2E_limits_workflowThatStartsItself_endsInError", "TestSubWorkflow_startsItselfWithoutEnd_isRefused"}},
		{text: "An expression that grows without end fails its step and not the engine",
			tests: []string{"TestE2E_limits_expressionThatGrowsWithoutEnd_failsTheStep", "FuzzEval_anyExpression_ends"}},
		{text: "A broken timer in a stored run fails its step and not the engine",
			tests: []string{"TestRestart_invalidTimerInASavedRun_failsTheNodeAndNotTheEngine"}},
		{text: "Any schema, document, e-mail, fiscal note, page list or OpenAPI file is read or refused, without a crash (fuzz)",
			tests: []string{"FuzzCheckSchema_anyText_isAnsweredWithProblems", "FuzzParse_anyMarkdown_givesBlocksOrAnError", "FuzzParse_anyMessage_isReadOrRefused",
				"FuzzParseXML_anyNote_isReadOrRefused", "FuzzConvert_anyDocument_isConvertedOrRefused", "FuzzParsePages_anySelection_staysInsideTheFile"}},
		{text: "A filter from outside never changes the SQL statement (fuzz)",
			tests: []string{"FuzzFind_anyFilter_neverChangesTheStatement"}},
		{text: "One million rows are loaded with less than 512 MB", tests: []string{"TestLargeRows_FromFileToTable"}},
		{text: "Memory stays level over days", missing: "the longest load in CI is what you ask of the Rehearsal workflow, 5 hours at most"},
	}},
	{"Workflows", []promise{
		{text: "Branches, conditions, joins, loops and sub-workflows run in the right order",
			tests: []string{"TestWorkflowExecutionSuite", "TestWorkflowOrchestrationSuite", "TestE2E_feature_branches_runAndJoin", "TestE2E_feature_edges_followOnlyWhatApplies", "TestE2E_feature_foreach_runsABodyWithTwoNodes"}},
		{text: "A failed step is tried again, takes the error path, or ends the run in error",
			tests: []string{"TestWorkflowResilienceSuite", "TestHandleNodeFailure_WaitsLongerBeforeEachTry"}},
		{text: "A sub-workflow that fails fails the step that waits for it",
			tests: []string{"TestE2E_feature_subWorkflowThatFails_failsItsStep", "TestSubWorkflow_thatFails_followsTheErrorEdge", "TestSubWorkflow_thatFails_startsANewOneForEachTry"}},
		{text: "A step that waits for its next try is tried after a restart",
			tests: []string{"TestResume_TriesAFailedStepAgain_WhenItWaitedForItsNextTry", "TestSubWorkflow_restartedBeforeItsNextTry_goesOn"}},
		{text: "The same idempotency key starts one run",
			tests: []string{"TestE2E_TriggerWorkflow_Idempotency_Deduplication", "TestE2E_TriggerWorkflow_Idempotency_DifferentKeys"}},
		{text: "When a step fails, the steps before it are undone, the last one first, also when a replica is killed on the way",
			tests: []string{"TestE2E_undo_lastStepFirstWhenAStepFails", "TestRestart_nodeKilledDuringAnUndoByAWorker_theUndoEndsAndThePriorityHolds"}},
		{text: "A run is started again from the step you choose", tests: []string{"TestE2E_replay_startsFromAStep", "TestE2E_replay_batchFixesFailedExecutions"}},
		{text: "A cancelled run stays cancelled", tests: []string{"TestE2E_cancelSleepingWorkflow_staysCancelled"}},
	}},
	{"Several replicas", []promise{
		{text: "Limits, priorities and joined events count across replicas",
			tests: []string{"TestMultiNode_ConcurrencyLimitCountsAcrossNodes", "TestMultiNode_PriorityDecidesWhoStartsFirst", "TestMultiNode_DebounceJoinsEventsOfAllNodes"}},
		{text: "An answer, a cancel or a retry works on any replica",
			tests: []string{"TestMultiNode_AwakeableResolvedOnNonOwnerNode", "TestMultiNode_AnswerByKeyOnNonOwnerNode", "TestMultiNode_CancelOnNonOwnerNode", "TestMultiNode_RetryOnNonOwnerNode"}},
		{text: "A replica that the others cannot reach, with the database still there", missing: "needs a network that can be cut between containers"},
	}},
	{"How work comes in and goes out", []promise{
		{text: "Workers do each step once, and another one takes the step of a dead worker",
			tests: []string{"TestE2E_Workers_DoEachStepOnce", "TestE2E_Workers_StepOfADeadWorker", "TestMultiNode_WorkersOnEveryNode"}},
		{text: "Webhooks, queues, e-mail and schedules start one run each time",
			tests: []string{"TestE2E_POST_webhook_triggersWorkflow", "TestE2E_queueTrigger_runsOncePerMessageAndPublishes", "TestE2E_feature_emailTrigger_startsOneRunPerMessage", "TestE2E_feature_cron_runsOnceAMinute"}},
		{text: "A webhook with a key refuses who does not have it", tests: []string{"TestE2E_webhookAPI_auth"}},
		{text: "A person decides, and the answer chooses the path", tests: []string{"TestE2E_feature_approval_theAnswerChoosesThePath"}},
		{text: "A failed run tells who asked to know", tests: []string{"TestE2E_feature_failureNotice_goesByMailAndWebhook"}},
		{text: "AI nodes answer, decide and stop at the spending limit",
			tests: []string{"TestE2E_feature_ai_answersInEveryNode", "TestE2E_feature_ai_decides", "TestE2E_feature_ai_spendLimitStopsTheNextCall"}},
	}},
}
