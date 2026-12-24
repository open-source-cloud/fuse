// Package cloud runs the cloud packages and the queue triggers against emulators of AWS, GCP and
// Azure, over the network and with the official SDKs (ADR-0062). The unit tests next to the code
// use in-process fakes; these check what a fake cannot, such as FIFO queues, dead letter queues,
// SNS delivering to SQS and signed URLs that a server accepts.
//
//	make cloud-up && make test-cloud && make cloud-down
//
// CLOUD_TEST_AWS_ENDPOINT, CLOUD_TEST_GCP_ENDPOINT and CLOUD_TEST_AZURE_ENDPOINT point the tests
// somewhere else.
package cloud
