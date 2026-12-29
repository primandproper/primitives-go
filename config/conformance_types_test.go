package config_test

import (
	analyticsconfigpkg "github.com/primandproper/primitives-go/v3/analytics/config"
	analyticsposthogpkg "github.com/primandproper/primitives-go/v3/analytics/posthog"
	analyticssegmentpkg "github.com/primandproper/primitives-go/v3/analytics/segment"
	authenticationargon2pkg "github.com/primandproper/primitives-go/v3/authentication/argon2"
	authenticationoauth2serverconfigpkg "github.com/primandproper/primitives-go/v3/authentication/oauth2server/config"
	authenticationtokensconfigpkg "github.com/primandproper/primitives-go/v3/authentication/tokens/config"
	authenticationwebauthnpkg "github.com/primandproper/primitives-go/v3/authentication/webauthn"
	authenticationwebauthnconfigpkg "github.com/primandproper/primitives-go/v3/authentication/webauthn/config"
	authorizationconfigpkg "github.com/primandproper/primitives-go/v3/authorization/config"
	cacheconfigpkg "github.com/primandproper/primitives-go/v3/cache/config"
	cacheredispkg "github.com/primandproper/primitives-go/v3/cache/redis"
	capitalismconfigpkg "github.com/primandproper/primitives-go/v3/capitalism/config"
	capitalismrevenuecatpkg "github.com/primandproper/primitives-go/v3/capitalism/revenuecat"
	capitalismstripepkg "github.com/primandproper/primitives-go/v3/capitalism/stripe"
	circuitbreakingconfigpkg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	circuitbreakingpartitionedconfigpkg "github.com/primandproper/primitives-go/v3/circuitbreaking/partitioned/config"
	"github.com/primandproper/primitives-go/v3/config"
	cookiespkg "github.com/primandproper/primitives-go/v3/cookies"
	cookiesconfigpkg "github.com/primandproper/primitives-go/v3/cookies/config"
	cryptographyencryptionconfigpkg "github.com/primandproper/primitives-go/v3/cryptography/encryption/config"
	cryptographyencryptionkmsawspkg "github.com/primandproper/primitives-go/v3/cryptography/encryption/kms/aws"
	cryptographyencryptionkmsgcppkg "github.com/primandproper/primitives-go/v3/cryptography/encryption/kms/gcp"
	databaseconfigpkg "github.com/primandproper/primitives-go/v3/database/config"
	databasepostgrespgnotifypkg "github.com/primandproper/primitives-go/v3/database/postgres/pgnotify"
	distributedlockconfigpkg "github.com/primandproper/primitives-go/v3/distributedlock/config"
	distributedlockpostgrespkg "github.com/primandproper/primitives-go/v3/distributedlock/postgres"
	distributedlockredispkg "github.com/primandproper/primitives-go/v3/distributedlock/redis"
	emailconfigpkg "github.com/primandproper/primitives-go/v3/email/config"
	emailmailgunpkg "github.com/primandproper/primitives-go/v3/email/mailgun"
	emailmailjetpkg "github.com/primandproper/primitives-go/v3/email/mailjet"
	emailpostmarkpkg "github.com/primandproper/primitives-go/v3/email/postmark"
	emailresendpkg "github.com/primandproper/primitives-go/v3/email/resend"
	emailsendgridpkg "github.com/primandproper/primitives-go/v3/email/sendgrid"
	emailsespkg "github.com/primandproper/primitives-go/v3/email/ses"
	embeddingscoherepkg "github.com/primandproper/primitives-go/v3/embeddings/cohere"
	embeddingsconfigpkg "github.com/primandproper/primitives-go/v3/embeddings/config"
	embeddingsollamapkg "github.com/primandproper/primitives-go/v3/embeddings/ollama"
	embeddingsopenaipkg "github.com/primandproper/primitives-go/v3/embeddings/openai"
	encodingpkg "github.com/primandproper/primitives-go/v3/encoding"
	eventcapturejsonlpkg "github.com/primandproper/primitives-go/v3/eventcapture/jsonl"
	eventstreamconfigpkg "github.com/primandproper/primitives-go/v3/eventstream/config"
	eventstreamwebsocketpkg "github.com/primandproper/primitives-go/v3/eventstream/websocket"
	featureflagsconfigpkg "github.com/primandproper/primitives-go/v3/featureflags/config"
	featureflagslaunchdarklypkg "github.com/primandproper/primitives-go/v3/featureflags/launchdarkly"
	featureflagsposthogpkg "github.com/primandproper/primitives-go/v3/featureflags/posthog"
	httpclientpkg "github.com/primandproper/primitives-go/v3/httpclient"
	idempotencyconfigpkg "github.com/primandproper/primitives-go/v3/idempotency/config"
	jobspkg "github.com/primandproper/primitives-go/v3/jobs"
	jobsconfigpkg "github.com/primandproper/primitives-go/v3/jobs/config"
	llmanthropicpkg "github.com/primandproper/primitives-go/v3/llm/anthropic"
	llmconfigpkg "github.com/primandproper/primitives-go/v3/llm/config"
	llmopenaipkg "github.com/primandproper/primitives-go/v3/llm/openai"
	messagequeueconfigpkg "github.com/primandproper/primitives-go/v3/messagequeue/config"
	messagequeuekafkapkg "github.com/primandproper/primitives-go/v3/messagequeue/kafka"
	messagequeuepubsubpkg "github.com/primandproper/primitives-go/v3/messagequeue/pubsub"
	messagequeueredispkg "github.com/primandproper/primitives-go/v3/messagequeue/redis"
	messagequeuesqspkg "github.com/primandproper/primitives-go/v3/messagequeue/sqs"
	notificationsasyncablypkg "github.com/primandproper/primitives-go/v3/notifications/async/ably"
	notificationsasyncconfigpkg "github.com/primandproper/primitives-go/v3/notifications/async/config"
	notificationsasyncpusherpkg "github.com/primandproper/primitives-go/v3/notifications/async/pusher"
	notificationsasyncssepkg "github.com/primandproper/primitives-go/v3/notifications/async/sse"
	notificationsasyncwebsocketpkg "github.com/primandproper/primitives-go/v3/notifications/async/websocket"
	notificationsmobileapnspkg "github.com/primandproper/primitives-go/v3/notifications/mobile/apns"
	notificationsmobileconfigpkg "github.com/primandproper/primitives-go/v3/notifications/mobile/config"
	notificationsmobilefcmpkg "github.com/primandproper/primitives-go/v3/notifications/mobile/fcm"
	observabilitypkg "github.com/primandproper/primitives-go/v3/observability"
	observabilityloggingconfigpkg "github.com/primandproper/primitives-go/v3/observability/logging/config"
	observabilityloggingotelgrpcpkg "github.com/primandproper/primitives-go/v3/observability/logging/otelgrpc"
	observabilitymetricsconfigpkg "github.com/primandproper/primitives-go/v3/observability/metrics/config"
	observabilitymetricsotelgrpcpkg "github.com/primandproper/primitives-go/v3/observability/metrics/otelgrpc"
	observabilityprofilingconfigpkg "github.com/primandproper/primitives-go/v3/observability/profiling/config"
	observabilityprofilingpprofpkg "github.com/primandproper/primitives-go/v3/observability/profiling/pprof"
	observabilityprofilingpyroscopepkg "github.com/primandproper/primitives-go/v3/observability/profiling/pyroscope"
	observabilitytracingcloudtracepkg "github.com/primandproper/primitives-go/v3/observability/tracing/cloudtrace"
	observabilitytracingconfigpkg "github.com/primandproper/primitives-go/v3/observability/tracing/config"
	observabilitytracingoteltracepkg "github.com/primandproper/primitives-go/v3/observability/tracing/oteltrace"
	ratelimitingconfigpkg "github.com/primandproper/primitives-go/v3/ratelimiting/config"
	ratelimitingredispkg "github.com/primandproper/primitives-go/v3/ratelimiting/redis"
	retryconfigpkg "github.com/primandproper/primitives-go/v3/retry/config"
	routingbackendschipkg "github.com/primandproper/primitives-go/v3/routing/backends/chi"
	routingbackendsginpkg "github.com/primandproper/primitives-go/v3/routing/backends/gin"
	routingbackendshttprouterpkg "github.com/primandproper/primitives-go/v3/routing/backends/httprouter"
	routingbackendsstdlibpkg "github.com/primandproper/primitives-go/v3/routing/backends/stdlib"
	routingconfigpkg "github.com/primandproper/primitives-go/v3/routing/config"
	searchtextalgoliapkg "github.com/primandproper/primitives-go/v3/search/text/algolia"
	searchtextconfigpkg "github.com/primandproper/primitives-go/v3/search/text/config"
	searchtextelasticsearchpkg "github.com/primandproper/primitives-go/v3/search/text/elasticsearch"
	searchvectorconfigpkg "github.com/primandproper/primitives-go/v3/search/vector/config"
	searchvectorpgvectorpkg "github.com/primandproper/primitives-go/v3/search/vector/pgvector"
	searchvectorqdrantpkg "github.com/primandproper/primitives-go/v3/search/vector/qdrant"
	secretsconfigpkg "github.com/primandproper/primitives-go/v3/secrets/config"
	secretsgcppkg "github.com/primandproper/primitives-go/v3/secrets/gcp"
	secretskubernetespkg "github.com/primandproper/primitives-go/v3/secrets/kubernetes"
	secretsssmpkg "github.com/primandproper/primitives-go/v3/secrets/ssm"
	servergrpcpkg "github.com/primandproper/primitives-go/v3/server/grpc"
	serverhttppkg "github.com/primandproper/primitives-go/v3/server/http"
	smsconfigpkg "github.com/primandproper/primitives-go/v3/sms/config"
	smstwiliopkg "github.com/primandproper/primitives-go/v3/sms/twilio"
	uploadsconfigpkg "github.com/primandproper/primitives-go/v3/uploads/config"
	uploadsobjectstoragepkg "github.com/primandproper/primitives-go/v3/uploads/objectstorage"
	webhooksinboundconfigpkg "github.com/primandproper/primitives-go/v3/webhooks/inbound/config"
)

// configTypes is every config type in the module: every type that declares a
// ValidateWithContext. TestConfigConformance_EveryConfigTypeIsListed fails
// when one is missing, so a new config cannot skip the checks in
// conformance_test.go.
// operatorRequired, where set, says why the zero value cannot validate: a
// field the library has no business choosing a default for. Everything else
// must validate at its zero value, because everything else has a default.
var configTypes = []conformanceCase{
	{zero: analyticsconfigpkg.SourceConfig{}, operatorRequired: "the analytics vendor is a deployment choice"},
	{zero: analyticsconfigpkg.Config{}, operatorRequired: "the analytics vendor is a deployment choice"},
	{zero: analyticsposthogpkg.Config{}, operatorRequired: "the API key is a credential"},
	{zero: analyticssegmentpkg.Config{}, operatorRequired: "the API token is a credential"},
	{zero: authenticationargon2pkg.Config{}},
	{zero: authenticationoauth2serverconfigpkg.Config{}},
	{zero: authenticationtokensconfigpkg.Config{}, operatorRequired: "the current key ID, issuer and audience are the deployment's own"},
	{zero: authenticationtokensconfigpkg.KeysConfig{}, operatorRequired: "the keys are credentials"},
	{zero: authenticationtokensconfigpkg.VerifierConfig{}, operatorRequired: "the provider, issuer and audience are the ones the deployment's issuer uses"},
	{zero: authenticationwebauthnpkg.Config{}, operatorRequired: "the relying party is the deployment's own domain"},
	{zero: authenticationwebauthnconfigpkg.Config{}, operatorRequired: "the relying party and the session cache provider are the deployment's own"},
	{zero: authorizationconfigpkg.Config{}},
	{zero: cacheconfigpkg.Config{}, operatorRequired: "whether a cache lives in-process or in Redis is a deployment choice"},
	{zero: cacheredispkg.Config{}, operatorRequired: "the Redis addresses are the deployment's own"},
	{zero: capitalismconfigpkg.Config{}, operatorRequired: "the payment provider is a deployment choice"},
	{zero: capitalismrevenuecatpkg.Config{}, operatorRequired: "the webhook secret is a credential"},
	{zero: capitalismstripepkg.Config{}, operatorRequired: "the API key and webhook secret are credentials"},
	{zero: circuitbreakingconfigpkg.Config{}},
	{zero: circuitbreakingpartitionedconfigpkg.Config{}},
	{zero: config.ClientTLS{}},
	{zero: cookiespkg.Config{}, operatorRequired: "how long a cookie lasts is the deployment's own choice"},
	{zero: cookiesconfigpkg.EncryptorConfig{}, operatorRequired: "the provider and keys are the deployment's own"},
	{zero: cryptographyencryptionconfigpkg.Config{}, operatorRequired: "the provider and key are the deployment's own"},
	{zero: cryptographyencryptionconfigpkg.KeysConfig{}, operatorRequired: "the keys are credentials"},
	{zero: cryptographyencryptionkmsawspkg.Config{}, operatorRequired: "the key and region are the deployment's own"},
	{zero: cryptographyencryptionkmsgcppkg.Config{}, operatorRequired: "the key is the deployment's own"},
	{zero: databaseconfigpkg.Config{}, operatorRequired: "the connection details are the deployment's own"},
	{zero: databaseconfigpkg.ConnectionDetails{}, operatorRequired: "the connection details are the deployment's own"},
	{zero: databasepostgrespgnotifypkg.Config{}, operatorRequired: "the channel and connection string are the deployment's own"},
	{zero: distributedlockconfigpkg.Config{}, operatorRequired: "the lock provider is a deployment choice, and noop has to be named"},
	{zero: distributedlockpostgrespkg.Config{}},
	{zero: distributedlockredispkg.Config{}, operatorRequired: "the Redis addresses are the deployment's own"},
	{zero: emailconfigpkg.Config{}, operatorRequired: "the email provider is a deployment choice"},
	{zero: emailmailgunpkg.Config{}, operatorRequired: "the domain and API key are the deployment's own"},
	{zero: emailmailjetpkg.Config{}, operatorRequired: "the API keys are credentials"},
	{zero: emailpostmarkpkg.Config{}, operatorRequired: "the server token is a credential"},
	{zero: emailresendpkg.Config{}, operatorRequired: "the API token is a credential"},
	{zero: emailsendgridpkg.Config{}, operatorRequired: "the API token is a credential"},
	{zero: emailsespkg.Config{}, operatorRequired: "the region is the deployment's own"},
	{zero: embeddingscoherepkg.Config{}, operatorRequired: "the API key is a credential"},
	{zero: embeddingsconfigpkg.Config{}},
	{zero: embeddingsollamapkg.Config{}},
	{zero: embeddingsopenaipkg.Config{}, operatorRequired: "the API key is a credential"},
	{zero: encodingpkg.Config{}, operatorRequired: "the content type is the caller's choice"},
	{zero: eventcapturejsonlpkg.Config{}, operatorRequired: "the file path is the deployment's own"},
	{zero: eventstreamconfigpkg.Config{}, operatorRequired: "the event stream provider is a deployment choice"},
	{zero: eventstreamwebsocketpkg.Config{}},
	{zero: featureflagsconfigpkg.Config{}, operatorRequired: "the feature flag provider is a deployment choice"},
	{zero: featureflagslaunchdarklypkg.Config{}, operatorRequired: "the SDK key is a credential"},
	{zero: featureflagsposthogpkg.Config{}, operatorRequired: "the API keys are credentials"},
	{zero: httpclientpkg.Config{}},
	{zero: idempotencyconfigpkg.Config{}, operatorRequired: "the cache and lock providers are deployment choices"},
	{zero: jobspkg.SchedulerConfig{}},
	{zero: jobspkg.PoolConfig{}, operatorRequired: "the topic is the deployment's own"},
	{zero: jobsconfigpkg.PoolConfig{}, operatorRequired: "the topic is the deployment's own"},
	{zero: jobsconfigpkg.SchedulerConfig{}, operatorRequired: "the lock provider is a deployment choice"},
	{zero: jobsconfigpkg.JobConfig{}, operatorRequired: "a job has to say when it runs"},
	{zero: llmanthropicpkg.Config{}, operatorRequired: "the API key is a credential"},
	{zero: llmconfigpkg.Config{}, operatorRequired: "the LLM provider is a deployment choice"},
	{zero: llmopenaipkg.Config{}, operatorRequired: "the API key is a credential"},
	{zero: messagequeueconfigpkg.MessageQueueConfig{}, operatorRequired: "the queue provider is a deployment choice"},
	{zero: messagequeueconfigpkg.Config{}, operatorRequired: "the queue providers are deployment choices"},
	{zero: messagequeuekafkapkg.SASLConfig{}},
	{zero: messagequeuekafkapkg.Config{}, operatorRequired: "the brokers and group are the deployment's own"},
	{zero: messagequeuepubsubpkg.Config{}, operatorRequired: "the project is the deployment's own"},
	{zero: messagequeueredispkg.Config{}, operatorRequired: "the Redis addresses are the deployment's own"},
	{zero: messagequeuesqspkg.Config{}},
	{zero: notificationsasyncablypkg.Config{}, operatorRequired: "the API key is a credential"},
	{zero: notificationsasyncconfigpkg.Config{}, operatorRequired: "the notification provider is a deployment choice"},
	{zero: notificationsasyncpusherpkg.Config{}, operatorRequired: "the app credentials are the deployment's own"},
	{zero: notificationsasyncssepkg.Config{}},
	{zero: notificationsasyncwebsocketpkg.Config{}},
	{zero: notificationsmobileapnspkg.Config{}, operatorRequired: "the signing key and team are the deployment's own"},
	{zero: notificationsmobileconfigpkg.Config{}, operatorRequired: "the push provider is a deployment choice"},
	{zero: notificationsmobilefcmpkg.Config{}},
	{zero: observabilitypkg.Config{}},
	{zero: observabilityloggingconfigpkg.Config{}},
	{zero: observabilityloggingotelgrpcpkg.Config{}, operatorRequired: "the collector endpoint is the deployment's own"},
	{zero: observabilitymetricsconfigpkg.Config{}},
	{zero: observabilitymetricsotelgrpcpkg.Config{}, operatorRequired: "the collector endpoint and interval are the deployment's own"},
	{zero: observabilityprofilingconfigpkg.Config{}, selectiveSubDefaults: "only the selected provider's block is defaulted: the unselected ones must stay nil for validation to read them as unconfigured"},
	{zero: observabilityprofilingpprofpkg.Config{}},
	{zero: observabilityprofilingpyroscopepkg.Config{}, operatorRequired: "the server address is the deployment's own"},
	{zero: observabilitytracingcloudtracepkg.Config{}, operatorRequired: "the project is the deployment's own"},
	{zero: observabilitytracingconfigpkg.Config{}},
	{zero: observabilitytracingoteltracepkg.Config{}, operatorRequired: "the collector endpoint is the deployment's own"},
	{zero: ratelimitingconfigpkg.Config{}, operatorRequired: "the rate limiter name and provider are deployment choices"},
	{zero: ratelimitingredispkg.Config{}, operatorRequired: "the limiter name and the Redis addresses are the deployment's own"},
	{zero: retryconfigpkg.Config{}},
	{zero: routingbackendschipkg.Config{}, operatorRequired: "the service name is the deployment's own"},
	{zero: routingbackendsginpkg.Config{}, operatorRequired: "the service name is the deployment's own"},
	{zero: routingbackendshttprouterpkg.Config{}, operatorRequired: "the service name is the deployment's own"},
	{zero: routingbackendsstdlibpkg.Config{}, operatorRequired: "the service name is the deployment's own"},
	{zero: routingconfigpkg.Config{}, operatorRequired: "the router is a deployment choice"},
	{zero: routingconfigpkg.SecurityHeadersConfig{}},
	{zero: searchtextalgoliapkg.Config{}, operatorRequired: "the app ID and API key are the deployment's own"},
	{zero: searchtextconfigpkg.Config{}, operatorRequired: "the search provider is a deployment choice"},
	{zero: searchtextelasticsearchpkg.Config{}, operatorRequired: "the address is the deployment's own"},
	{zero: searchvectorconfigpkg.Config{}, operatorRequired: "the vector store is a deployment choice"},
	{zero: searchvectorpgvectorpkg.Config{}, operatorRequired: "the dimension is the embedding model's"},
	{zero: searchvectorqdrantpkg.Config{}, operatorRequired: "the address and dimension are the deployment's own"},
	{zero: secretsconfigpkg.Config{}},
	{zero: secretsgcppkg.Config{}, operatorRequired: "the project is the deployment's own"},
	{zero: secretskubernetespkg.Config{}, operatorRequired: "the namespace is the deployment's own"},
	{zero: secretsssmpkg.Config{}, operatorRequired: "the region is the deployment's own"},
	{zero: servergrpcpkg.Config{}},
	{zero: serverhttppkg.AppleAppSiteAssociationConfig{}},
	{zero: serverhttppkg.Config{}},
	{zero: smsconfigpkg.Config{}, operatorRequired: "the SMS provider is a deployment choice"},
	{zero: smstwiliopkg.Config{}, operatorRequired: "the account credentials are the deployment's own"},
	{zero: uploadsconfigpkg.Config{}, operatorRequired: "the storage provider and bucket are the deployment's own"},
	{zero: uploadsobjectstoragepkg.BackblazeB2Config{}, operatorRequired: "the credentials and region are the deployment's own"},
	{zero: uploadsobjectstoragepkg.FilesystemConfig{}, operatorRequired: "the root directory is the deployment's own"},
	{zero: uploadsobjectstoragepkg.R2Config{}, operatorRequired: "the account and credentials are the deployment's own"},
	{zero: uploadsobjectstoragepkg.Config{}, operatorRequired: "the storage provider and bucket are the deployment's own", selectiveSubDefaults: "only a selected, configured filesystem block is defaulted: validation reads the others as unconfigured by their being zero"},
	{zero: webhooksinboundconfigpkg.Config{}, operatorRequired: "the provider, topic and secret are the deployment's own"},
	{zero: webhooksinboundconfigpkg.HMACConfig{}, operatorRequired: "the signing header is the sender's"},
}
