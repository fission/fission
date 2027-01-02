# RFC protocol specs (TLA+)

These models check concurrent protocols in the router, executor, admission webhook, state store and workflow engine.
Update the model when you change a protocol.
Run TLC before you implement the change.
Each model links to its source and to the list of expected failures.
For each entry in that list, the text before the colon names the configuration without its `.cfg` extension.
The text after the colon names the expected violation.

| Spec | Models | For |
|------|--------|-----|
| [`benchprobe.tla`](benchprobe.tla) · [checks](benchprobe.checks) | Route readiness and cold-start timing | RFC-0020 benchmarks |
| [`benchcalls.tla`](benchcalls.tla) · [checks](benchcalls.checks) | API call counts across process restarts and stale scrapes | RFC-0020 benchmarks |
| [`benchsetup.tla`](benchsetup.tla) · [checks](benchsetup.checks) | Package readiness and replacement during benchmark setup and cleanup | RFC-0020 benchmarks |
| [`benchrun.tla`](benchrun.tla) · [checks](benchrun.checks) | Scenario deadlines, cancellation and checkpoint replacement | RFC-0020 benchmarks |
| [`webhookcert.tla`](webhookcert.tla) · [checks](webhookcert.checks) | Webhook certificate reuse and independent reloads | RFC-0028 Helm upgrades |
| [`queue.tla`](queue.tla) · [checks](queue.checks) | Queue lease/settle lifecycle: visibility timeout, re-lease, epoch-guarded ack/nack | RFC-0021 `Queue`, RFC-0024 dispatcher |
| [`workflowfold.tla`](workflowfold.tla) · [checks](workflowfold.checks) | CAS-append event-log fold: racing reconcilers, crash/replan, retries, cancel, terminal stability | RFC-0021 `EventLog`, RFC-0022 engine |
| [`workflowbranch.tla`](workflowbranch.tla) · [checks](workflowbranch.checks) | Parallel-region protocol: concurrent branches over one CAS log, join discipline (unique, all-branches-ok), fail-fast, nothing-after-join | RFC-0022 phase 3 Parallel/Map |
| [`workflowbackoff.tla`](workflowbackoff.tla) · [checks](workflowbackoff.checks) | Task reentry after Catch and retry timing | RFC-0022 workflow engine |
| [`workflowresponse.tla`](workflowresponse.tla) · [checks](workflowresponse.checks) | Shutdown and timeout during HTTP response reads | RFC-0022 workflow engine |
| [`workflowdelivery.tla`](workflowdelivery.tla) · [checks](workflowdelivery.checks) | Function delivery identity across replay and retry | RFC-0022 workflow engine |
| [`workflowadvance.tla`](workflowadvance.tla) · [checks](workflowadvance.checks) | Choice and Catch cycles during replay | RFC-0022 workflow engine |
| [`workflowpublish.tla`](workflowpublish.tla) · [checks](workflowpublish.checks) | Immediate workflow completion and large final results | RFC-0022 workflow engine |
| [`workflowdeadline.tla`](workflowdeadline.tla) · [checks](workflowdeadline.checks) | Run deadline checks during quiet waits and status retries | RFC-0022 workflow engine |
| [`workflowdispatch.tla`](workflowdispatch.tla) · [checks](workflowdispatch.checks) | Dispatch after cancellation and missing history during replay or retry | RFC-0022 workflow engine |
| [`workflowstart.tla`](workflowstart.tla) · [checks](workflowstart.checks) | Start, missing Workflow and deletion races | RFC-0022 workflow engine |
| [`workflowwait.tla`](workflowwait.tla) · [checks](workflowwait.checks) | Wait revisits before acknowledgment and replay after upgrade | RFC-0022 workflow engine |
| [`workflowtimer.tla`](workflowtimer.tla) · [checks](workflowtimer.checks) | Timer delivery across cancellation, cleanup and lease expiry | RFC-0022 workflow engine |
| [`workflowspill.tla`](workflowspill.tla) · [checks](workflowspill.checks) | Replay of large outputs after duplicate completions | RFC-0022 workflow engine |
| [`workflowlate.tla`](workflowlate.tla) · [checks](workflowlate.checks) | Concurrent output and checkpoint writes during cleanup | RFC-0022 workflow engine |
| [`workflowretention.tla`](workflowretention.tla) · [checks](workflowretention.checks) | Retention ties, stale listings and late finalizer cleanup | RFC-0022 workflow engine |
| [`workflowregion.tla`](workflowregion.tla) · [checks](workflowregion.checks) | Failure selection on replay and timer ownership across regions | RFC-0022 workflow engine |
| [`kafkastart.tla`](kafkastart.tla) · [checks](kafkastart.checks) | [Durable starting offsets before readiness](mq.md#kafka-startup) | Kafka trigger |
| [`kafkaready.tla`](kafkaready.tla) · [checks](kafkaready.checks) | Kafka partition offsets at startup | MQ trigger |
| [`mqshutdown.tla`](mqshutdown.tla) · [checks](mqshutdown.checks) | MQ consumer startup and shutdown during leadership loss | MQ trigger |
| [`kedarepair.tla`](kedarepair.tla) · [checks](kedarepair.checks) | Missing KEDA resources and tenant removal | MQ trigger |
| [`kedachild.tla`](kedachild.tla) · [checks](kedachild.checks) | KEDA resource ownership during trigger replacement and cleanup | MQ trigger |
| [`mqconsumer.tla`](mqconsumer.tla) · [checks](mqconsumer.checks) | Consumer identity across retries and trigger replacement | MQ trigger |
| [`muxadmit.tla`](muxadmit.tla) · [checks](muxadmit.checks) | Trigger admission across public mux builds and retries | Router |
| [`triggerstatus.tla`](triggerstatus.tla) · [checks](triggerstatus.checks) | Delayed admission decisions during trigger edits, replacement and deletion | Router |
| [`mqstatus.tla`](mqstatus.tla) · [checks](mqstatus.checks) | Subscription status during provider handoff | MQ trigger |
| [`cursoridentity.tla`](cursoridentity.tla) · [checks](cursoridentity.checks) | Topic cursor ownership during an upgrade | MQ trigger |
| [`cursorretry.tla`](cursorretry.tla) · [checks](cursorretry.checks) | Topic cursor recovery after the last delivery | MQ trigger |
| [`eventlogsub.tla`](eventlogsub.tla) · [checks](eventlogsub.checks) | Topic subscription: AppendAny publishers, overlapping consumers with a version-CAS KV cursor, poison→ErrorTopic, min-cursor retention | RFC-0027 statestore MQ provider |
| [`purgeprogress.tla`](purgeprogress.tla) · [checks](purgeprogress.checks) | Concurrent cleanup of the last key after a worker stops | RFC-0023 State service |
| [`purgemark.tla`](purgemark.tla) · [checks](purgemark.checks) | State cleanup racing with writes and a second worker | RFC-0023 State service |
| [`stateindex.tla`](stateindex.tla) · [checks](stateindex.checks) | State API readiness and initial Function index | RFC-0023 State service |
| [`statecleanup.tla`](statecleanup.tla) · [checks](statecleanup.checks) | State ownership checks before each purge page and finalizer release | RFC-0023 State service |
| [`watchreplace.tla`](watchreplace.tla) · [checks](watchreplace.checks) | Replacement events during an informer relist | Controller, builder, workflow and versioning watches |
| [`quota.tla`](quota.tla) · [checks](quota.checks) | Keyspace quota under concurrent writers: check-then-act vs atomic reserve+commit against a `MaxKeys` budget | RFC-0023 `statesvc` scoped KV quota (invariant S3) |
| [`aliasgc.tla`](aliasgc.tla) · [checks](aliasgc.checks) | Retention-GC vs alias-create race: two-phase sweep, delete-time alias re-check | RFC-0025 versions/aliases GC (invariants V2/V3) |
| [`endpointadmission.tla`](endpointadmission.tla) · [checks](endpointadmission.checks) | Per-pod admission across slice removal, delayed picks and reappearance | RFC-0002 router |
| [`endpointreplay.tla`](endpointreplay.tla) · [checks](endpointreplay.checks) | Namespace readiness and slice ownership after label updates | RFC-0002 and RFC-0028 router |
| [`poolhandoff.tla`](poolhandoff.tla) · [checks](poolhandoff.checks) | Slot assignment and cancellation during specialization | RFC-0002 executor |
| [`poollookup.tla`](poollookup.tla) · [checks](poollookup.checks) | Cancelled pool requests and late replies | Pool manager |
| [`poollifecycle.tla`](poollifecycle.tla) · [checks](poollifecycle.checks) | Pool size zero, runtime updates and delayed requests | Pool manager |
| [`fnfinal.tla`](fnfinal.tla) · [checks](fnfinal.checks) | Function finalizer patches during a schema upgrade or concurrent edit | Executor |
| [`funcdispatch.tla`](funcdispatch.tla) · [checks](funcdispatch.checks) | Function deletion, backend transitions and finalizer retries | Executor |
| [`specwrite.tla`](specwrite.tla) · [checks](specwrite.checks) | Spec update and Package build conflicts | CLI |
| [`specprune.tla`](specprune.tla) · [checks](specprune.checks) | Spec adoption, prune selection and delete preconditions | CLI |
| [`conditionwait.tla`](conditionwait.tla) · [checks](conditionwait.checks) | Condition waits during resource replacement and delayed readiness | CLI and executor |
| [`readywrite.tla`](readywrite.tla) · [checks](readywrite.checks) | Executor readiness during a conflicting status update | Executor |
| [`functionready.tla`](functionready.tla) · [checks](functionready.checks) | Function readiness during Package publication | Builder manager and executor |
| [`buildrequest.tla`](buildrequest.tla) · [checks](buildrequest.checks) | Package request identity across retries and watches | CLI and builder manager |
| [`pkgstatus.tla`](pkgstatus.tla) · [checks](pkgstatus.checks) | Package build requests and prebuilt status changes | CLI |
| [`pkgwatch.tla`](pkgwatch.tla) · [checks](pkgwatch.checks) | Package identity and build completion during a CLI watch | CLI |
| [`functionedit.tla`](functionedit.tla) · [checks](functionedit.checks) | Function edits after a conflict with an optional Package write | CLI |
| [`routeedit.tla`](routeedit.tla) · [checks](routeedit.checks) | Partial HTTP trigger edits and duplicate checks on retry | CLI |
| [`envedit.tla`](envedit.tla) · [checks](envedit.checks) | Partial Environment updates and conflicting writes | CLI |
| [`envdispatch.tla`](envdispatch.tla) · [checks](envdispatch.checks) | Environment cache misses, update retries and name reuse | Executor |
| [`imageadoption.tla`](imageadoption.tla) · [checks](imageadoption.checks) | Idle image Deployments after executor restart | RFC-0012 pool manager |
| [`poolownership.tla`](poolownership.tla) · [checks](poolownership.checks) | Warm pod selection and idle OCI pool cleanup | Pool manager |
| [`poolclaim.tla`](poolclaim.tla) · [checks](poolclaim.checks) | Competing exclusive pod claims under informer lag and name reuse | Pool manager |
| [`poolprobe.tla`](poolprobe.tla) · [checks](poolprobe.checks) | First readiness probe and retry for a replacement pod | Pool manager |
| [`warmfeed.tla`](warmfeed.tla) · [checks](warmfeed.checks) | Warm pod readiness before and after queue registration | Pool manager |
| [`readyqueue.tla`](readyqueue.tla) · [checks](readyqueue.checks) | Warm pod queue notification, cancellation and exclusive consumption | Pool manager |
| [`mqdirect.tla`](mqdirect.tla) · [checks](mqdirect.checks) | [Direct function responses and retries](mq.md#direct-delivery) | Kafka and statestore |
| [`mqreply.tla`](mqreply.tla) · [checks](mqreply.checks) | [Response size, completeness and settlement](mq.md#response-topics) | Kafka and statestore |
| [`kafkafirst.tla`](kafkafirst.tla) · [checks](kafkafirst.checks) | [Replay before the first successful delivery](mq.md#kafka-first-record) | Classic Kafka trigger |
| [`kafkaretry.tla`](kafkaretry.tla) · [checks](kafkaretry.checks) | [Partition progress and output reuse](mq.md#kafka-partition-retries) | Classic Kafka trigger |
| [`kafkaack.tla`](kafkaack.tla) · [checks](kafkaack.checks) | Kafka offset marking after output publication | Classic Kafka trigger |
| [`watchlife.tla`](watchlife.tla) · [checks](watchlife.checks) | Kubernetes watch cancellation and reconnect | KubernetesWatchTrigger |
| [`cronowner.tla`](cronowner.tla) · [checks](cronowner.checks) | Timer registration and queued delivery | Tenant removal, replacement and shutdown |
| [`publisher.tla`](publisher.tla) · [checks](publisher.checks) | Webhook publisher worker handoff | Timer and Kubernetes watch triggers |
| [`tenantreplay.tla`](tenantreplay.tla) · [checks](tenantreplay.checks) | Staged resources after transient list errors | Dynamic tenancy |
| [`tenantrefresh.tla`](tenantrefresh.tla) · [checks](tenantrefresh.checks) | Tenant cache reads and membership publication | Dynamic tenancy |
| [`routetenant.tla`](routetenant.tla) · [checks](routetenant.checks) | Tenant removal during route publication and mux rebuild | RFC-0013 |
| [`bundle.tla`](bundle.tla) · [checks](bundle.checks) | Startup failure, worker cancellation and job completion | Fission bundle |
| [`tooltenant.tla`](tooltenant.tla) · [checks](tooltenant.checks) | MCP tool withdrawal on tenant removal | RFC-0011 |
| [`pooldefault.tla`](pooldefault.tla) · [checks](pooldefault.checks) | Default executor selection | Executor |
| [`snapshotrefs.tla`](snapshotrefs.tla) · [checks](snapshotrefs.checks) | Configuration references unique to a snapshot | Executor |
| [`deployrefresh.tla`](deployrefresh.tla) · [checks](deployrefresh.checks) | Configuration rollout target and concurrent edits | Container and newdeploy executors |
| [`deploymarker.tla`](deploymarker.tla) · [checks](deploymarker.checks) | Configuration rollouts with equal numeric sums | Container and newdeploy executors |
| [`configwatch.tla`](configwatch.tla) · [checks](configwatch.checks) | Secret and ConfigMap changes during leader election | Executor |
| [`configadopt.tla`](configadopt.tla) · [checks](configadopt.checks) | Offline configuration changes during pool adoption | Executor |
| [`refreshretry.tla`](refreshretry.tla) · [checks](refreshretry.checks) | Partial failures during a configuration refresh | Executor |
| [`streamstart.tla`](streamstart.tla) · [checks](streamstart.checks) | Cold start deadlines for streaming requests | Router |
| [`poolrotate.tla`](poolrotate.tla) · [checks](poolrotate.checks) | Configuration refresh across environments | Executor |
| [`poolruntime.tla`](poolruntime.tla) · [checks](poolruntime.checks) | Runtime replacement before asynchronous pod cleanup | Pool manager |
| [`poolreplay.tla`](poolreplay.tla) · [checks](poolreplay.checks) | Repeated Function events after pod adoption | Pool manager |
| [`kvfast.tla`](kvfast.tla) · [checks](kvfast.checks) | PostgreSQL writes without a TTL | Statestore |
| [`kvrow.tla`](kvrow.tla) · [checks](kvrow.checks) | Key expiry during PostgreSQL row and insert conflicts | Statestore |
| [`kvwait.tla`](kvwait.tla) · [checks](kvwait.checks) | Key expiry while waiting for a SQL connection | Statestore |
| [`queuewait.tla`](queuewait.tla) · [checks](queuewait.checks) | Queue visibility during SQL connection waits | Statestore |
| [`queuededup.tla`](queuededup.tla) · [checks](queuededup.checks) | Concurrent enqueue with one queue and key | Statestore |
| [`dlqlookup.tla`](dlqlookup.tla) · [checks](dlqlookup.checks) | Dead-letter lookup during a store upgrade | Router |
| [`dlqredrive.tla`](dlqredrive.tla) · [checks](dlqredrive.checks) | Batched dead-letter redrive and confirmed counts | CLI |
| [`asyncattempts.tla`](asyncattempts.tla) · [checks](asyncattempts.checks) | Function attempt limits across worker loss and redrive | Router |
| [`asynclease.tla`](asynclease.tla) · [checks](asynclease.checks) | Async delivery budget after a delayed lease reply | Router |
| [`asyncscope.tla`](asyncscope.tla) · [checks](asyncscope.checks) | Async deduplication across resolved targets | Router |
| [`asyncpin.tla`](asyncpin.tla) · [checks](asyncpin.checks) | Async delivery during a version route miss | Router |
| [`archivelist.tla`](archivelist.tla) · [checks](archivelist.checks) | Archive listing during concurrent deletion | Storage service |
| [`archiveput.tla`](archiveput.tla) · [checks](archiveput.checks) | Atomic local archive publication | Storage service and package CLI |
| [`uploadretry.tla`](uploadretry.tla) · [checks](uploadretry.checks) | Upload retries and checksum identity | Fetcher and package CLI |
| [`specfiles.tla`](specfiles.tla) · [checks](specfiles.checks) | Archive selection and cleanup | CLI spec apply |
| [`specpaths.tla`](specpaths.tla) · [checks](specpaths.checks) | Portable archive declarations | CLI package create and spec apply |
| [`zippublish.tla`](zippublish.tla) · [checks](zippublish.checks) | ZIP source selection and replacement | Fetcher and CLI |
| [`archivereuse.tla`](archivereuse.tla) · [checks](archivereuse.checks) | Shared object selection | CLI spec apply |
| [`archivedownload.tla`](archivedownload.tla) · [checks](archivedownload.checks) | Download integrity and competing writers | Storage service and client |
| [`archiveprune.tla`](archiveprune.tla) · [checks](archiveprune.checks) | Archive cleanup during shutdown and Package creation | Storage service |
| [`prunescope.tla`](prunescope.tla) · [checks](prunescope.checks) | Archive references across tenant namespaces | Storage service |
| [`archiveref.tla`](archiveref.tla) · [checks](archiveref.checks) | Source and deployment archive references | Storage service |
| [`s3scan.tla`](s3scan.tla) · [checks](s3scan.checks) | S3 archive selection and incomplete listings | Storage service |
| [`coldowner.tla`](coldowner.tla) · [checks](coldowner.checks) | Function identity after pool specialization | Executor |
| [`buildlog.tla`](buildlog.tla) · [checks](buildlog.checks) | Build log retention across builder and manager releases | Builder, builder manager |
| [`wsevent.tla`](wsevent.tla) · [checks](wsevent.checks) | WebSocket holds across pod replacement and idle scans | Executor |
| [`directload.tla`](directload.tla) · [checks](directload.checks) | Direct runtime loads through Docker and image volumes | CLI and executor |
| [`specializeretry.tla`](specializeretry.tla) · [checks](specializeretry.checks) | Executor and fetcher retries during runtime startup | Fetcher |
| [`fetchrecovery.tla`](fetchrecovery.tla) · [checks](fetchrecovery.checks) | Recovery of interrupted fetches after container restart | Fetcher |
| [`fetchstage.tla`](fetchstage.tla) · [checks](fetchstage.checks) | Overlapping archive downloads and publication | Fetcher |
| [`buildfiles.tla`](buildfiles.tla) · [checks](buildfiles.checks) | Source staging and cleanup across concurrent build attempts | Builder, builder manager |
| [`buildpipe.tla`](buildpipe.tla) · [checks](buildpipe.checks) | Builder output, cancellation and process exit | Builder |
| [`pluginorder.tla`](pluginorder.tla) · [checks](pluginorder.checks) | Plugin discovery and alias precedence | CLI |
| [`localwatch.tla`](localwatch.tla) · [checks](localwatch.checks) | Source notifications during startup and bursts | CLI, RFC-0018 |
| [`localreload.tla`](localreload.tla) · [checks](localreload.checks) | Local reload staging, rollback and cleanup | CLI, RFC-0018 |
| [`localbuilder.tla`](localbuilder.tla) · [checks](localbuilder.checks) | Local wrapper approval and image tag changes | CLI |
| [`pkgcommand.tla`](pkgcommand.tla) · [checks](pkgcommand.checks) | CLI package updates, rebuilds and function references | CLI, RFC-0029 |
| [`prebuilt.tla`](prebuilt.tla) · [checks](prebuilt.checks) | Recovery from a failed build with a prebuilt deployment | CLI and builder manager |
| [`envroll.tla`](envroll.tla) · [checks](envroll.checks) | Partial image rollouts, retries and rollback | Newdeploy |
| [`envscope.tla`](envscope.tla) · [checks](envscope.checks) | Environment references and runtime image changes | Builder manager, newdeploy and CLI |
| [`pkgscope.tla`](pkgscope.tla) · [checks](pkgscope.checks) | Package references with an omitted namespace | Builder manager, versioning, executors and CLI |
| [`readinessdelivery.tla`](readinessdelivery.tla) · [checks](readinessdelivery.checks) | Recovering interrupted Function status writes | Builder manager |
| [`deploymentready.tla`](deploymentready.tla) · [checks](deploymentready.checks) | Deployment readiness after a Package edit | Builder manager |
| [`pkgrollback.tla`](pkgrollback.tla) · [checks](pkgrollback.checks) | Interrupted deployment and rollback | Builder manager, RFC-0029 |
| [`packageinit.tla`](packageinit.tla) · [checks](packageinit.checks) | First deployment edit during Package initialization | Builder manager, RFC-0029 |
| [`buildresult.tla`](buildresult.tla) · [checks](buildresult.checks) | Package archive and status writes during source edits and rebuilds | Builder manager, RFC-0029 |
| [`aliaswrite.tla`](aliaswrite.tla) · [checks](aliaswrite.checks) | Alias edits, rollback history and resolution waits | CLI, RFC-0025 |
| [`aliasresult.tla`](aliasresult.tla) · [checks](aliasresult.checks) | Recovering a committed promotion or rollback | CanaryConfig, RFC-0025 |
| [`canaryreset.tla`](canaryreset.tla) · [checks](canaryreset.checks) | Canary restart scheduling and status conflicts | Canary controller and CLI |
| [`canarystep.tla`](canarystep.tla) · [checks](canarystep.checks) | Canary traffic and status decisions during concurrent updates | CanaryConfig, RFC-0025 |
| [`addressowner.tla`](addressowner.tla) · [checks](addressowner.checks) | Router address publication and concurrent resolution across Function changes | RFC-0002, RFC-0025 |
| [`toolstatus.tla`](toolstatus.tla) · [checks](toolstatus.checks) | MCP status retries after ownership changes | RFC-0011 |
| [`toolname.tla`](toolname.tla) · [checks](toolname.checks) | MCP tool name conflicts and owner withdrawal | RFC-0011 |
| [`triggerowner.tla`](triggerowner.tla) · [checks](triggerowner.checks) | HTTPTrigger replacement and stale reconciliation | RFC-0013 |
| [`aliasrefresh.tla`](aliasrefresh.tla) · [checks](aliasrefresh.checks) | Sticky keys and replacement alias weights on both listeners | RFC-0013 and RFC-0025 |
| [`aliasdrift.tla`](aliasdrift.tla) · [checks](aliasdrift.checks) | Environment changes during alias resolution | RFC-0025 |
| [`aliasowner.tla`](aliasowner.tla) · [checks](aliasowner.checks) | Alias resolution across Function replacement | RFC-0025 |
| [`toolqueue.tla`](toolqueue.tla) · [checks](toolqueue.checks) | MCP Function and alias event ordering | RFC-0025 |
| [`toolalias.tla`](toolalias.tla) · [checks](toolalias.checks) | MCP tool withdrawal and alias fallback | RFC-0025 |
| [`externalroute.tla`](externalroute.tla) · [checks](externalroute.checks) | External route cleanup across tenants and delayed watch events | [RFC-0007](../0007-gateway-api-route-provider.md#route-ownership-and-cleanup) |
| [`routewake.tla`](routewake.tla) · [checks](routewake.checks) | Function creation during trigger lookup | RFC-0013 |
| [`routeowner.tla`](routeowner.tla) · [checks](routeowner.checks) | Function replacement and pinned route ownership | RFC-0013 and RFC-0025 |
| [`claimcleanup.tla`](claimcleanup.tla) · [checks](claimcleanup.checks) | Failed specialization and Istio target cleanup | Pool manager |
| [`podaddress.tla`](podaddress.tla) · [checks](podaddress.checks) | Pod ownership at adoption and address validation on a cache hit | Pool manager |
| [`podpublish.tla`](podpublish.tla) · [checks](podpublish.checks) | Post-specialization writes during drain and pod replacement | RFC-0002 |
| [`podshutdown.tla`](podshutdown.tla) · [checks](podshutdown.checks) | Generated preStop hooks and the pod termination deadline | Runtime and fetcher |
| [`idledrain.tla`](idledrain.tla) · [checks](idledrain.checks) | Idle pod identity during drain and deletion | RFC-0002 |
| [`executorsweep.tla`](executorsweep.tla) · [checks](executorsweep.checks) | Startup cleanup after a concurrent update or replacement | Executor reaper |
| [`serviceadoption.tla`](serviceadoption.tla) · [checks](serviceadoption.checks) | Headless Service ownership after executor downtime | RFC-0002 and RFC-0025 |
| [`versionservice.tla`](versionservice.tla) · [checks](versionservice.checks) | FunctionVersion retirement and headless Service cleanup | RFC-0025 pool manager |
| [`servicepublish.tla`](servicepublish.tla) · [checks](servicepublish.checks) | Background Service publication during updates and deletion | RFC-0002 pool manager |
| [`poolplacement.tla`](poolplacement.tla) · [checks](poolplacement.checks) | Tenant pod cleanup and Service ownership during deletion | Pool manager |
| [`adoptpass.tla`](adoptpass.tla) · [checks](adoptpass.checks) | Executor adoption, orphan cleanup and startup cancellation | Executor |
| [`routefamily.tla`](routefamily.tla) · [checks](routefamily.checks) | Executor readiness after Service address family changes | Executor |
| [`routecheck.tla`](routecheck.tla) · [checks](routecheck.checks) | Dual-stack executor probe timeouts and recovery | Executor |
| [`executorha.tla`](executorha.tla) · [checks](executorha.checks) | Executor rollout readiness and leader endpoint ownership | Executor |
| [`warmhandoff.tla`](warmhandoff.tla) · [checks](warmhandoff.checks) | Provisioner shutdown and timer callbacks during an executor handoff | RFC-0026 |
| [`warmdemand.tla`](warmdemand.tla) · [checks](warmdemand.checks) | Eager worker admission across repeated reconciles | RFC-0026 |
| [`warmup.tla`](warmup.tla) · [checks](warmup.checks) | Provisioner workers across disable and re-enable | RFC-0026 |
| [`cpuadmission.tla`](cpuadmission.tla) · [checks](cpuadmission.checks) | CPU admission during a metrics outage | Pool manager |
| [`cpuscope.tla`](cpuscope.tla) · [checks](cpuscope.checks) | Pool CPU measurements after pod replacement | Pool manager |
| [`podcleanup.tla`](podcleanup.tla) · [checks](podcleanup.checks) | Delayed deletion of specialized pods | Pool manager |
| [`poolselector.tla`](poolselector.tla) · [checks](poolselector.checks) | Immutable selectors for plain and per-image pools | Pool manager |
| [`pooldeployment.tla`](pooldeployment.tla) · [checks](pooldeployment.checks) | Pool Deployment updates, adoption and deletion | Pool manager |
| [`poolenv.tla`](poolenv.tla) · [checks](poolenv.checks) | Consistent environment reads during specialization and deployment updates | Pool manager |
| [`pooladopt.tla`](pooladopt.tla) · [checks](pooladopt.checks) | Restart adoption, pool ownership and concurrent specialization | Pool manager |
| [`poolreap.tla`](poolreap.tla) · [checks](poolreap.checks) | Idle scan, concurrent traffic and address reuse | RFC-0002 executor |
| [`deploymentcache.tla`](deploymentcache.tla) · [checks](deploymentcache.checks) | Address sharing and deletion of deployment cache entries | Newdeploy and container executors |
| [`deployhit.tla`](deployhit.tla) · [checks](deployhit.checks) | Cached Service and Deployment identity | Container and newdeploy executors |
| [`createrace.tla`](createrace.tla) · [checks](createrace.checks) | Concurrent creation of Services, Deployments and autoscalers | Container and newdeploy executors |
| [`createrollback.tla`](createrollback.tla) · [checks](createrollback.checks) | Rollback after failed specialization | Container and newdeploy executors |
| [`objectteardown.tla`](objectteardown.tla) · [checks](objectteardown.checks) | Deletion of a function or version | Container and newdeploy executors |
| [`deploymentwait.tla`](deploymentwait.tla) · [checks](deploymentwait.checks) | Deployment polling deadlines | Container and newdeploy executors |
| [`scalestart.tla`](scalestart.tla) · [checks](scalestart.checks) | Cold starts and concurrent scaling | Container and newdeploy executors |
| [`scalelookup.tla`](scalelookup.tla) · [checks](scalelookup.checks) | Cache reads during scale-to-zero | Newdeploy and container executors |
| [`idlepass.tla`](idlepass.tla) · [checks](idlepass.checks) | Idle candidate filtering, policy reads and snapshot lifetime | Executor idle reaper |
| [`idlescale.tla`](idlescale.tla) · [checks](idlescale.checks) | Deployment scale decisions across taps, replacement and concurrent updates | Newdeploy and container executors |
| [`slicehandoff.tla`](slicehandoff.tla) · [checks](slicehandoff.checks) | Entry lifetime across concurrent Add and Delete handlers | RFC-0002 router |
| [`poolwait.tla`](poolwait.tla) · [checks](poolwait.checks) | Queue admission and completion of the last pending specialization | RFC-0002 executor |
| [`routerexit.tla`](routerexit.tla) · [checks](routerexit.checks) | Terminal router Pod evidence and concurrent admission reuse | Pool manager |
| [`routerdrain.tla`](routerdrain.tla) · [checks](routerdrain.checks) | Listener drain, pending slot releases and manager deadline | Router |
| [`tapbatch.tla`](tapbatch.tla) · [checks](tapbatch.checks) | Batched router liveness updates during an executor stall | Executor client |
| [`slotconfirm.tla`](slotconfirm.tla) · [checks](slotconfirm.checks) | Lost address replies and confirmation timeouts | Executor and router |
| [`poolrelease.tla`](poolrelease.tla) · [checks](poolrelease.checks) | Pool admission IDs, UnTap replay and address reuse | Executor and router |
| [`routerprefix.tla`](routerprefix.tla) · [checks](routerprefix.checks) | Matched trigger prefixes and subtree separators | Router |
| [`routerescape.tla`](routerescape.tla) · [checks](routerescape.checks) | Escaped path boundaries across retries | Router |
| [`servicerefusal.tla`](servicerefusal.tla) · [checks](servicerefusal.checks) | Cached Service refusal during scale-to-zero | Router |
| [`routerretry.tla`](routerretry.tla) · [checks](routerretry.checks) | Router retry, stream drain and UnTap ownership | Router |
| [`addressdelivery.tla`](addressdelivery.tla) · [checks](addressdelivery.checks) | Local pool slot release and router handoff | Pool manager |
| [`leaderreserve.tla`](leaderreserve.tla) · [checks](leaderreserve.checks) | Reservation ownership and rejection during leadership changes | Pool manager |

## Webhook certificate upgrades

The `webhookcert` model lets two webhook replicas and the API server load a Helm upgrade in any order.
When the existing certificate qualifies for reuse, every replica must remain trusted throughout the upgrade.
The model covers incomplete metadata, renewal, DNS changes and explicit rotation as separate cases.
When rotation is necessary, it checks agreement after all three consumers reload.
It does not guarantee uninterrupted admission during rotation or model X.509 validation.
`TestWebhookCertificateUpgrade` checks the rendered certificate against every webhook configuration.
`TestWebhookCertificateSources` covers supplied certificates and cert-manager.

## Pool adoption

`pooladopt.tla` models two pods with distinct addresses for one function generation.
Each successful claim must leave the pod reachable through the pool cache used by admission and idle cleanup.
A repeated adoption must preserve active requests.
A new adoption starts with no request charged.
The model covers completed claims and a concurrent cold start.
It excludes a crash between the Kubernetes patch and local publication,
shared service addresses and requests that started on the previous executor.
`TestD1ClaimedPodsReachable` exercises the real adoption path against a fake Kubernetes client.

## Warm pool lifecycle

The `poollifecycle` model follows one Environment name and a plain and an image pool.
A request can read an Environment before an update and reach the pool manager after it.
Only the current revision can supply a pool.
Size zero disables both pools.
A runtime change also updates an image pool created before the plain pool.
The model treats completed reconciliation as atomic and assumes successful API operations.
It excludes requests already specializing, informer lag and the legacy fixed pool size for Environment versions below 3.
See `TestPoolLifecycle`, `TestPoolLifecycleReplacement` and `TestEnvPoolsizeUpdate`.

The `poollookup` model checks one caller and a serial pool manager.
Cancellation must let the caller leave before or after the manager accepts the request.
A late reply must still let the manager return to work.
These checks cover enabled actions, without assuming that Kubernetes calls finish within a fixed time.
See `TestPoolLookupCancellation`.

## Function deletion

The `fnfinal` model checks addition and removal of the executor finalizer.
A concurrent writer can add another finalizer, replace the Function, edit the spec or start deletion.
The executor must preserve fields that its Go types cannot represent.
The model assumes one conflicting edit and a successful live read on retry.
It excludes retry exhaustion and API outages.
See `TestFunctionFinalizerPatch` and `TestFunctionFinalizerSchemaUpgrade`.

The `funcdispatch` model follows one Function key after a successful reconcile.
A cache miss requires API confirmation before cleanup.
Failed cleanup must leave enough information to retry.
If an executor switch and deletion arrive together, both owners must finish cleanup before finalizer release.
A retry must preserve a replacement UID's finalizer.
If deletion starts while an operator disables finalizers, the pending deletion still requires cleanup.
The model checks decisions within one executor lifetime.
It treats backend success as complete cleanup and excludes individual Kubernetes writes and eventual retry scheduling.
See `TestFunctionCacheMiss`, `TestFunctionCleanupRetry`, `TestFunctionDeleteAfterSwitch`,
`TestFunctionFinalizerReplacement` and `TestFunctionFinalizerDrain`.

## Benchmark progress

`benchprobe` checks up to four attempts with equal durations.
It accepts only a complete 2xx before the deadline and excludes only leading 404 responses.
Negative controls accept a partial response, a redirect or a late success, or discard a disconnect.
`TestProbeTiming` checks unequal durations and retry delays.
`TestColdStartProbe` checks the HTTP behavior.
The model excludes retries inside the HTTP transport.

`benchcalls` checks two pods with independent counters and process identities.
Each series present at the first read must still exist and must not decrease.
A new series contributes its full value.
The model assumes direct reads at both boundaries.
The negative controls sum across pods or within a pod too early, ignore new series, reuse a cached sample or omit a valid count.
`TestReadAPICounters`, `TestAPICounterSeries` and `TestAPICountersDelta` check the pod proxy and comparison rules.
The model excludes concurrent background traffic and the time between individual pod reads.

`benchsetup` models one literal package with a persisted or controller-supplied status.
It checks the observation used to start a scenario and the UID used during detached cleanup.
A package can be replaced after the readiness decision.
The model does not assume atomic creation of the Function and Package.
`TestCodePackageSetup` exercises the corresponding harness operations.

The `benchsetup-early` and `benchsetup-identity` controls violate `ValidSample` by accepting an unready or changed package.
The `benchsetup-name` control violates `KeepReplacement` by deleting a replacement during cleanup.

The `benchrun` model covers three scenarios so a crash can interrupt replacement of the first checkpoint.
The negative checks truncate the previous snapshot, accept a late sample or start work after observing parent cancellation.
`TestScenarioTimeout` and `TestRunCancellation` exercise the corresponding Go paths.
The model assumes atomic same-directory rename and excludes storage failure and drivers that ignore cancellation.

## Alias edits and rollback

The `aliaswrite` model follows a digest update or a rollback selected from alias history.
One competing change can occur before the write or during the wait.
The controller can resolve the target after the write.
The model checks that status changes can retry and that only the written generation can confirm resolution.
Six negative controls remove checks for identity, deployment ownership, generation, history, controller observation or the target of the wait.
`TestRollbackConflict` and `TestAliasWaitAfterWrite` also cover deletion, which the model omits.

## Environment reconciliation

The `specwrite` model allows one competing write before the spec update or the Package status update.
It checks that a retry preserves finalizers and cannot overwrite a replacement, ownership transfer, spec edit or running build.
The five negative checks remove one safeguard each.
`TestSpecWriteConflict` and `TestSpecWritePackageStatus` exercise the corresponding client retries.
The model starts after any wait for an earlier build and excludes multiple competing writes.

The `specprune` model follows one listed resource through planning and deletion.
Adoption lets a spec update a declared object.
Only an object owned by this deployment and missing from the spec can be pruned.
A conflict can require a fresh read before retrying the delete.
The negative checks broaden adoption, allow an empty deployment UID, accept a replacement or an ownership transfer, or write during a dry run.
`TestSpecPruneOwnership` and `TestSpecPruneConflict` cover the selection and retry paths.
The model assumes one competing write and excludes explicit deletion by name.

The `conditionwait` model starts before or after resource creation.
It binds a wait to the first UID and follows generation changes on that object.
It checks all three condition statuses and prevents a deleted or replaced object from satisfying the wait.
A failed rebuild can leave the Function generation unchanged.
The executor must preserve that failure when a delayed callback arrives.
The CLI also ignores a contradictory success left by an older writer.
Six negative controls remove individual checks.
The model allows one competing event and assumes fair polling and eventual status refresh.
It excludes timeouts and API errors.
`TestWaitOnObject`, `TestWaitOnExplicitStatus`, `TestFunctionReadyPackageFailure` and `TestWait_FunctionCondition` cover the corresponding implementation paths.

The `readywrite` model follows a cached Function status write through one conflict and a live retry.
A metadata change must still permit readiness.
A package failure, deletion, replacement or generation change must stop the old callback.
A callback for a different revision can publish independently while the first write is in flight.
This model assumes a successful retry after one conflict.
It excludes API outages and exhausted retry budgets.

The `functionready` model starts with a Function ready for its previous generation.
A concurrent edit conflicts with the reference update or the status write.
A detached executor callback can arrive at any step.
After an unrelated metadata edit, the two builder conditions must describe the new generation.
A retry must leave a changed target alone.
Only an unpinned callback for the live UID and generation may report success.
Nine negative controls drop the API response, a retry or an identity check.
The model bounds contention to one conflict and assumes successful reads.
It excludes opt-out annotations, network errors and cross-object changes after the retry reads.
`TestFunctionPublicationAPI` checks server generation changes with envtest.
`TestFunctionPublicationConflict` and `TestFunctionReadyOwner` exercise concurrent edits and delayed callbacks.

The `buildrequest` model holds generation, timestamp, log and conditions fixed across two failures.
It checks that restarting a manager preserves the request and that a stale retry cannot overwrite a later failure.
A watcher follows the request from the status response or the first read.
Five negative controls remove ID rotation, preservation, initial binding, watch validation or retry validation.
The model assumes the CRD stores request IDs and writers assign unique IDs.
`TestBuildAttemptAPI` also checks older schemas that discard them.
A CLI that has already seen an ID stops if a writer drops it.

The `pkgstatus` model starts after a Package spec write and holds UID and generation fixed.
A builder or metadata writer can race the first read or the status commit.
A new failure can have the same timestamp and a newer observed generation.
An older CRD may discard the attempt ID, so a changed resource version invalidates a running build in that case.
The negative controls overwrite active work or a result, keep an obsolete attempt ID, or leave readiness stale.
`TestPackageStatusRace` and `TestSpecWritePackageStatus` exercise both CLI paths.
The model cannot distinguish identical terminal results with no change in recorded build evidence.

The `pkgwatch` model checks a terminal Package read before or after the watcher observes a pending build.
The command can queue a build or observe one during lookup or polling.
The negative checks accept a replacement, accept a deleting Package, miss a fast failure or forget a build seen during lookup or polling.
`TestWatchPackageBuildIdentity`, `TestWatchPackageBuildAttachment`, `TestUpdateWatchFastFailure`, `TestUpdateWatchObservedBuild` and `TestCreateWatchExistingBuild` exercise these cases.
A UID identifies an object across builder writes.
It cannot distinguish successive builds of that same object between polls.
The model excludes the shared builder log stream.

The `functionedit` model checks a timeout edit with up to one Function conflict.
It covers concurrent scaling, a builder stamp, a new Package binding and a replacement Function in any combination.
The five negative checks each remove one guard.
They show lost scaling changes, writes to a replacement or a different binding, a lost builder stamp and a repeated Package write.
`TestFunctionEditConflict` exercises the CLI retry path.
Package and Function writes are separate.
Stopping the Function edit does not undo a completed Package write.
The model excludes upload failures and controller reconciliation.

The `routeedit` model checks a host-only edit to a POST route.
One writer can move the route, create a potential collision or replace the trigger.
A retry must preserve a move, reject the collision and leave a replacement alone.
The other trigger is fixed during the check.
The model excludes changes to other triggers between list and write.
See `TestPartialRouteUpdate` and `TestRecheckRouteAfterConflict`.

The `envedit` model checks an Environment CPU request update against one competing write.
The client must retain the stored limit and any concurrent pool resize.
After a conflict it must validate against the new limit and stop if the UID changed.
With one competing write, one retry suffices.
The model excludes retry exhaustion and transport errors.
See `TestEnvironmentConflict` and `TestEnvironmentUpdateResources`.

The `envdispatch` model follows one name across a runtime image update, deletion and recreation.
The dispatcher keeps the last successfully processed Environment for the next image comparison.
A cache miss requires a confirmed API deletion before cleanup.
If the queue combines a deletion and creation, a successful dispatch retires the old UID.
The model treats each handler pass as one result.
It checks delivery of cleanup notifications and excludes partial handler effects and Kubernetes deletion failures.
See `TestEnvironmentReadFailure` and `TestEnvironmentReplacement`.

## Idle image pools after restart

The `imageadoption` model starts after an executor adopts one OCI Deployment
or fails to delete an idle one.
A failed deletion closes the old queue and leaves the Deployment eligible for a later scan.
The first request can attach it to a live pool before or after registration for cleanup.
The pool manager serializes attachment and idle scans.
A concurrent writer can still replace the Deployment or change its owner during a scan.
The model checks ownership and the outcome of a completed scan with at most one transient failure.
It assumes a successful pod list and excludes API outages, missed ticks and pod cache lag.
See `TestImageDeploymentAdoption`, `TestImagePoolDeleteRetry` and `TestPoolDeploymentTerminating`.

## Shared OCI images

The `poolownership` model checks four pools in one namespace.
Two Environments use the same image.
A queued name can point to another pool by the time a worker reads the pod.
Only the current pool may claim it.
A specialized pod keeps only its own image pool alive during an idle scan.
A failed list preserves all candidates.
The model assumes one visible pod, a consistent scan and expired idle windows.
It excludes informer lag during a scan and concurrent claims after the read.
See `poolclaim` for the patch version check and `TestPoolClaim` and `TestReapSharedImage` for the Go tests.

The `warmfeed` model follows a pod through a partial status report, readiness and one possible regression.
The queue can start before or after the first ready event.
A worker must recheck the pod before claiming it.
If readiness returns while the worker rejects a stale key, the queue must deliver the key again.
The model assumes successful cache reads, eventual watch delivery and a pod that becomes stable.
It treats a successful versioned claim as atomic.
`TestWarmPodDelivery` and `TestPoolClaim` cover the corresponding Go paths.

## Retiring a version

The `versionservice` model starts with a published Service or a worker that has already read the version.
A cleanup pass must wait for that worker and confirm that the API still reports the version missing.
The sweep removes the Service and its publication record together.
It must preserve a replacement version and other Services in the same workload namespace.

The model treats the cleanup pass as successful and serializes publication of a replacement with the sweep.
It excludes missed events during a restart, cross-executor writes and pod drainage.
`TestCleanupFunctionVersion` covers shared workload namespaces, name reuse and delete retries.
`TestVersionGCCacheMiss` checks the API confirmation.
`TestVersionedSpecialize` deletes one version in Kubernetes and checks that the other Service survives.

## Kafka offset marking

`kafkaack` models two ordered records in one partition.
A successful invocation settles a record once its configured response topic acknowledges the output.
An exhausted invocation settles after publishing to the error topic, or after the existing terminal drop when no error topic is configured.
A failed publication [holds the record for retry](mq.md#kafka-partition-retries) because a later mark would also cover it.
`TestDeliveryPrefix` exercises both output topics.

`Prefix` checks that every marked offset covers only settled records.
`SafeClose` and `NoLateMark` cover channel closure and cancellation observed before marking.
The final context check and mark form one model step.
Sarama can cancel between them in Go.
The model permits replay after a lost commit and does not guarantee exactly-once invocation.

## Kubernetes watch lifetime

`watchlife` models a single subscription with a pending API call, an open stream or a retry delay.
The controller reserves the subscription before opening a stream so tenant removal can cancel a pending call.
Only the dispatch loop closes stream handles, including a handle returned after cancellation.
It closes the failed stream before retrying and keeps outages local to that subscription.

`Owned` counts open handles.
`Scoped` checks that a withdrawn tenant cannot start or retain an uncancelled subscription.
`Isolated` rules out process exit on a reconnect failure.
`Quiescence` requires cancellation to eventually release all handles.
It assumes an API call eventually returns and the dispatch loop can run.
The model excludes resolver lag, resource versions and delivery of events already in flight.

`TestStopDuringRestart` and `TestOffboardDuringOpen` hold the API call open across cancellation.
`TestWatchReconnect` checks cursor handling and retry cancellation.
`TestKubernetesWatchTriggerDynamicTenant` tests removal and replacement in a cluster.

## Timer registration lifetime

`cronowner` starts with one schedule, a pending update and one queued delivery.
The timer must remove the schedule when the resolver withdraws the tenant or the manager stops.
A late update must check membership under the same lock.
Replacement and removal cancel the registration context so queued retries cannot use the old schedule.
Cancellation cannot undo a request that the router has already received.

`TestCronOwnership` checks cancellation and preserves an unrelated registration.
The model excludes cache lag, requests in flight and tenant reactivation.
`TestTimeTriggerDynamicTenant` checks reactivation in a cluster by deleting the trigger while the tenant is inactive,
then creating its target and checking that only the replacement fires.

## Webhook publisher worker lifetime

`publisher` models two concurrent sends and a worker that stops after draining its channel.
A sender can pause between channel insertion and incrementing the counter.
The counter tracks outstanding work, while the channel preserves send order.
The last decrement releases ownership in the same step so a new send can start a worker.
`Accounting` includes sends that have entered the channel but have yet to increment the counter.
`IdleExit`, `NoStranding`, `Ordered` and `Serialized` check worker ownership and FIFO processing.
The model excludes transport failures, cancellation and queue capacity.
`TestPublisherIdleExit` and `TestPublisherConcurrentDrain` check worker lifetime and concurrent sends.
`TestPublisherFullQueueCancellation` and `TestPublisherRetryAfterIdle` cover blocked sends and delayed retries.

## Retry staged resources on tenant onboarding

`tenantreplay` starts with one staged resource whose original event arrived before onboarding.
A single tenant key enters the resource controller queue.
List errors must leave that key eligible for retry.
Each attempt looks up the current tenant and checks membership again after listing.
`NoLoss` checks delivery for a tenant that stays active.
`NoStale` checks removal before retry and during a list.
`Progress` requires the work to finish under fair scheduling and eventual API recovery.
The model ends at queue insertion and excludes later resource processing and re-enrollment.
`TestTenantReplayListError` runs a controller-runtime worker through a transient list failure.
`TestTenantReplayRemovalBeforeRetry` and `TestTenantRemovalDuringList` cover the two removal windows.

## Tenant membership under delayed callbacks

`watchreplace` models an update with unchanged generation and content.
A replacement UID must trigger the same work as a create, subject to tenant membership and package readiness.
A workflow deletion request must wake the finalizer even when the generation stays the same.
The model checks filter decisions and excludes queue delivery.

`purgemark` checks one key with two cleanup workers and one new claimant.
Each worker obtains the current mark before it reads the owners.
A write clears the mark even if the key version starts again at one.
Workers may share a mark, but a worker may delete only entries that still carry the token it obtained.
The model assumes distinct tokens for new batches and one write after the claim.
It does not protect unchanged data if a claim arrives after the ownership check.

`purgeprogress` checks the last live key with two workers.
The owners stay unchanged, both workers can purge, and writes have stopped.
One worker may stop permanently, including after marking the key.
Weak fairness requires each surviving worker to keep taking enabled steps.
`NoMiss` requires a delete of this unchanged key to succeed while it is live.
`Finish` requires eventual removal.
To reproduce the old cycle locally, set `Steal = TRUE` and omit `INVARIANT NoMiss` in a copy of the positive configuration.
Each worker then replaces the other worker’s token before that worker can delete the key.

`stateindex` models two workers and a cached Function whose keyspace changes.
The first successful snapshot publishes readiness.
A failed list permits a retry, and ordinary reconciliation waits for initialization.
The model checks that late startup work cannot replace an applied update.
It assumes that the Function watch already queues changes.

`statecleanup` follows a delayed cleanup worker across two pages of keys.
A new claimant or a replacement can appear between checks.
An incomplete store reply must lead to a retry.
`NoPrematureRelease` prevents the worker from releasing the finalizer on such a reply.
See `TestPurgeRequiresExplicitEmptyPage` for the HTTP cases.
The worker checks the namespace and the deleting UID before each page, then verifies the UID again before removing the finalizer.
The model checks authorization at each snapshot.
It does not assume atomicity between Kubernetes and the key store.
See `TestPurgeBeforeClaimantIsIndexed`, `TestLatePurgePreservesReplacement` and `TestPurgeRechecksClaimantsPerPage`.

`tenantrefresh` follows one dynamic namespace through deletion or termination with a pending finalizer.
A delayed onboarding callback and two full refreshes can overlap.
Each writer reads the same informer cache and publishes its result before the next writer reads.
An onboarding callback checks the current tenant before adding its namespace.
Once all notifications finish, the resolver must exclude the removed tenant.
The model assumes successful reads and excludes static seeds, duplicate declarations and re-enrollment.
`TestDelayedTenantCreate` also checks UID replacement.
`TestTenantRefreshOrder` checks overlapping writers and preservation of the last snapshot on error.
`TestResolverSyncPredicate` and `TestResolverSkipsTerminatingTenant` check termination without a generation change.

## Route removal with a cluster-wide cache

`routetenant` models two namespaces with one route each.
One namespace leaves while a writer resolves an update and the router builds a mux.
The cache still lists both objects.
After cleanup, only active routes can enter the table.
A mux snapshot can predate cleanup, so the router must request another rebuild when cleanup changes the table.
The model checks the final mux after all pending work completes.
It assumes successful builds and one removal.
It excludes re-enrollment and requests already in flight.
`TestTenantRouteResync` checks public triggers, functions, aliases and versions before and after enrollment and removal.
`TestTenantPruneDuringResolve` checks late writes and unresolved references.

## Bundle startup and shutdown

`bundle` models a service that can start a worker before initialization finishes.
Only a healthy service can wait for a signal.
A job must finish when its entry point returns.
On startup failure the dispatcher cancels the worker before waiting for it.
If the worker fails first, the dispatcher must wake and report failure to Kubernetes.
`TestBundleLifecycle` checks services that block in their entry point and services that return after startup.
`TestServeListenerFailure` checks the worker error path for a required HTTP listener.
`TestRouterListenerFailure` and `TestExecutorListenerFailure` check propagation through the controller manager runnables.
Metrics and profiling listeners are optional and their failures do not cancel the service.
The model assumes a cooperative worker and one failure or signal at a time.
It excludes errors that a subsystem logs without returning.

## Tenant removal and queued MCP updates

`tooltenant` starts with an advertised tool and a pending Function event.
It interleaves a membership change and cleanup with the worker's read and publication.
After all work finishes, the removed tenant's tool must be absent even without a Function delete event.
The model starts at the resolver update and assumes one replica with successful event delivery.
It excludes API failures, multiple tenant changes and re-onboarding.
`TestTenantOnboardPredicate` checks that status and finalizer updates cannot restore membership.
`TestToolTenantWithdrawal` checks queued requests and transfer to another tenant.
`TestMCPDynamicTenant` stages a new tool between disable and re-enable on a dynamic cluster.

## Releasing a contested MCP tool name

`toolname` explores all reconciliation orders of three Functions competing for one name.
The first owner releases the name after the initial queue drains.
Another contender can withdraw before its retry.
Both rejected and evicted Functions must receive another chance when the name becomes free.
The worker must read the current Function before registration.
After the queue drains, the smallest eligible key must own the name.
The model tracks positive exposure for this name only.
It assumes successful status writes and one replica, and excludes API failures and transient SDK publication delays.
`TestToolNameHandoff` covers deletion, rename and opt-out.
`TestMCPToolNameHandoff` checks the advertised description and both Functions' conditions on a cluster.

## Default executor selection

`pooldefault` follows two requests to a Function with an empty or explicit pool manager executor.
The first request can start cold.
The second can use the local index after the first one completes.
The model checks local admission, executor dispatch, release ownership and a configuration change.
It assumes a healthy executor, successful specialization and an enabled endpoint index.

## Configuration references unique to a snapshot

`snapshotrefs` checks a configuration change after the live Function drops a reference.
The pool manager must refresh the generation that still mounts it.
An unrelated generation or a version of a previous Function with the same name must survive.
The model allows one transient lookup failure and assumes the version index is current.
It excludes deletion of the referenced object and partial pod deletion failures.

## Deployment configuration refresh

`deployrefresh` checks the rollout marker for a Function that references a ConfigMap.
The Deployment can run in another namespace and use a custom runtime name and image.
The model permits a replacement or a spec change between list and write.
A refresh of the original revision must change only the marker on the existing runtime container.
The model abstracts the marker calculation and excludes retries after unrelated status changes.

## Deployment configuration revisions

`deploymarker` models a Secret update and the disappearance of an optional ConfigMap.
Both configurations have the same numeric sum.
The template must change once and remain stable when the controller reads the same objects in reverse order.
The model represents the digest as an ordered pair and assumes no hash collision.
It excludes API read failures and changes between individual reads.

The two deployment executors preserve `RESOURCE_VERSION_COUNT` for compatibility.
They also set `fission.io/config-revision` on the pod template from the object identities and opaque resource versions.
The first update of an older template with references can trigger a rollout to add this annotation.

## Configuration changes during leader election

`configwatch` models one election and up to two updates or replacements of one key.
The watcher ignores the initial list and records changed keys before election.
Only the leader processes the queue and reads the latest revision.
Deletion clears a pending key without recycling pods while the object is absent.
An addition after the initial list must reach the leader even if the previous object was deleted.
The model excludes changes before the initial list and reconciliation errors.

## Configuration checks during pool adoption

`configadopt` models one specialized pod and up to two changes to a referenced object.
A change can occur between loading and publishing the pod or during an executor outage.
The old generation can remain pinned when the live Function drops the reference.
Adoption must reject a stale or unverified pod and keep a verified, unchanged pod warm.

The executor records a digest of object kinds, names, UIDs and resource versions before specialization.
It publishes the digest with the address on exclusive pods.
The new executor checks the matching generation against its synchronized cache.
A legacy pod with references and no digest requires a fresh cold start.
The model assumes a consistent read at load time and at adoption.
It does not model cache lag, concurrent cleanup, or requests routed before cleanup finishes.

## Partial configuration refresh

`refreshretry` models a live Function and a separate snapshot across two configuration revisions.
Either target can fail on the first attempt.
A retry must finish failed work without recycling successful targets again.
A newer revision during backoff must reach both targets.
The model assumes one leader, stable target identities and a successful retry.
It excludes crashes, duplicate queue deliveries after completion and partial work inside one executor call.

## Streaming cold starts

`streamstart` models a three-tick cold start and a two-tick classic function timeout.
Canceling specialization discards its progress, so a second attempt with the same deadline also fails.
A streaming request can wait for the pod while the stream watchdog and caller still bound the wait.
Idle expiry, maximum duration and disconnect each occur at tick one in separate scenarios.
The model stops at address resolution and assumes the executor can finish within its own specialization limit.

## Configuration refresh across environments

`poolrotate` models an alias and a live generation that both reference a changed object.
The two generations run in different environments.
A pod can be replaced after the list call.
The Function UID scopes the list and each pod UID guards its deletion.
The model assumes a successful refresh trigger and covers shared references.

## Runtime replacement during adoption

`poolruntime` starts with one specialized pod whose runtime container ID is available at claim time.
The claim must record the correct ID for the default name and for a custom name with or without a runtime PodSpec.
The model assumes that a supplied PodSpec contains the named runtime.
The pod UID and address remain stable when the runtime restarts.
The replacement can become ready before the cleanup worker removes the pod.
A cache lookup must reject the replacement even when the pod is ready.
After an executor restart, both the listed pod and the claim response must still identify the specialized process.
A temporary readiness change alone must preserve adoption.

The model checks the identity visible at each read.
It excludes older pods without a recorded ID, informer lag and EndpointSlice propagation.
`TestRuntimeIdentityBeforeCleanup` covers direct and Istio addresses and a replacement during the claim.

## Pool manager replay

`poolreplay` starts with one adopted pod of the current generation.
It checks that a repeat observation keeps the pod warm.
A generation change or a separate configuration refresh must recycle the pod.
The model excludes alias retention and assumes a stable Function UID.

## Async invocation keys

`asyncscope` explores two requests for each of four targets on a shared queue.
All requests have one caller key and stay unsettled.
`RightTarget` checks that each returned ID names a stored envelope for the requested target.
`SameID` checks that retries share that ID.
The three failing configurations each omit one target field from the key.
Each omission lets a request receive another target's ID.
The model assumes atomic enqueue and distinct encodings for distinct tuples.
The queue model below checks the atomicity assumption separately.

## Kafka startup

[Kafka startup and live broker tests](mq.md#kafka-startup) describe the offset commit and claim readiness models.
`kafkastart` checks that a restart preserves the assigned positions after readiness.
`kafkaready` checks the wait for all assigned partitions and startup cancellation.

## KEDA recovery

`kedarepair` starts after a successful reconcile of a trigger with authentication.
One child can disappear without a trigger edit.
The controller requests a check after five minutes and uses the workqueue retry path on API errors.
Healthy checks verify ownership and deletion state without reading Secret data.
They do not compare resource contents or repair arbitrary changes to the child spec.

The model allows one transient failure and assumes weak fairness for scheduled checks.
`Recovery` requires eventual repair or tenant removal.
`Quiescence` requires scheduled work to stop after tenant removal.
`InScope` checks membership at request start.
Removal during an in-flight API call is outside the model.
The `watch`, `retry` and `scope` cases omit scheduling, error retries and membership checks respectively.
Set `Fault` to `"cache"` in a copy of the positive configuration to reproduce the temporal failure when checks trust the cached trigger alone.

## KEDA child resources

`kedachild` models one Deployment, ScaledObject or TriggerAuthentication name.
A prior trigger can still own the resource while garbage collection is pending.
`CurrentOwner` rules out accepting that resource as a successful reconcile.
`SafeDelete` checks that cleanup preserves a foreign child even if ownership changes after the read.
The `exists`, `owner` and `revision` cases omit the create collision check, owner check and delete preconditions respectively.

The model treats a create conflict as a retry and combines UID and resource version into one identity.
It checks one child at a time.
It does not assume that all three resources change atomically or that garbage collection will finish.

## MQ consumer identity

`mqconsumer` models one classic trigger and one spec change or same-name replacement.
A delayed retry can arrive before or after that event.
A consumer can stop while a reconcile waits in the queue.
When the queue drains, `Current` checks the UID and generation and `Running` checks that the consumer is live.
`Stable` forbids stopping a matching live consumer on a retry.

The `filter` case drops a replacement event and `uid` reuses the previous object's consumer.
The `restart` case interrupts a live consumer and `dead` reuses a stopped consumer.
The model assumes a successful synchronous subscribe and one worker per key.
It does not detect a consumer that stops without a subsequent reconcile.

## MQ shutdown

`mqshutdown` models one consumer, two Kafka clients and one registration request.
Cancellation can precede setup, interrupt registration or follow a successful reply.
`NoStrandedReply` requires the manager to answer an accepted request before stopping.
`NoLostWakeup` checks that a cancelled startup can still return without a ready signal.
`Released` requires both clients of a registered consumer to close before the manager returns.
Each failing configuration removes one of these protections.

The model assumes that the Kafka library returns from consumption and client cleanup.
It does not bound network time or prove scheduling fairness.
The Go tests also cover concurrent stops, repeated session setup and a late subscription result.

## Subscription status during provider handoff

`muxadmit` checks the admission decision for two successive registrations of a trigger.
A repeat reconciliation, late arrival, rejection or shadowed route must never produce an early positive decision.
Failed builds and superseded snapshots must leave a newer registration pending.
The model treats the conflict result as an input.
`TestConflictMethodOwners` checks the first matching registration for each method.
`TestTriggerAdmissionWaitsForInstallation` exercises the publication order in the router.

`triggerstatus` checks a delayed router decision against one trigger lifecycle change and one concurrent condition write.
The three identity checks reject a replacement, a new generation and a deleting trigger.
The other fault cases omit the resource version, discard a foreign condition or abandon a valid retry.
`TestTriggerStatusRevision` exercises these conflicts against the Kubernetes status subresource.
`TestTriggerStatusRequests` checks the number of requests on a transition and a repeated observation.

`mqstatus` models a delayed result and one change to a trigger.
A replacement has a new UID and the same generation.
A provider change retains the UID and advances the generation.
The model tracks only conditions for the current generation.
It treats a guarded status update as atomic and omits persistent API failures.

`Current` rejects an old result applied to a replacement or newer specification.
`OwnerWins` protects a subscription result from a late release by the previous provider.
The failing configurations omit one guard each.
`TestTriggerStatusConflict` exercises the resource version conflict and retry paths with a fake client.

## Topic cursor ownership

`cursoridentity` models two identities with the same trigger name and different stream heads.
Both can attempt to claim a legacy cursor before either creates a scoped record.
Zero denotes a missing record in this model.
The legacy sequence is positive and either below both heads or above both heads.

`OneOwner` limits migration to one identity.
`NoSkip` prevents a starting position beyond the stream head.
`Independent` checks that other identities start at their own heads.
`Backlog` preserves a valid legacy position.
The failing configurations share a key, reuse the legacy position, or accept an impossible position.
The model covers initialization with fixed heads.
`TestCursorIdentity` also checks late writes from a previous subscriber.

## Topic cursor recovery

`cursorretry` starts after terminal delivery of one event.
The first cursor write fails or its response is lost.
A second consumer can advance the cursor before an idle poll.
The poll assumes that the store is available again and that a conflict reload succeeds.

`Recovered` requires the consumer to confirm durable progress after that poll.
`SafeTrim` keeps the retention floor at or below the durable cursor.
`Monotonic` protects a newer commit from the other consumer.
The failing configurations skip the retry, assume the failed write succeeded, or overwrite a newer cursor.
`TestIdleCursorRecovery` also checks delivery after a restart.

## PostgreSQL writes without a TTL

`kvfast` checks that the guarded statement returns the same version or conflict as a locked write.
It models an absent row, an expired row, and a live version 1 with or without an expiry.
Zero denotes a conflict.
Another writer can replace the row before the first attempt or the fallback.
The model assumes a statement that changes zero rows leaves the key untouched.
It treats the fallback as atomic.

The failing configurations ignore expiry, ignore the expected version, or reuse a stale decision after a concurrent change.
`TestPostgres_KVRowWait` covers changes to the expiry during lock waits.
`BenchmarkPostgresKVWrite` compares overwrites, conditional updates, expiring writes and creates on a local test database.

## Key expiry during PostgreSQL writes

`kvrow` models a writer waiting on an existing row or a pending insert.
The first transaction can commit a version that expires at tick one or roll back.
Rollback restores a live value for an existing row and leaves an absent key for an insert.
The waiting writer can create, overwrite, update or delete.
`Live` and `Expired` check the resulting version or conflict.
`FreshTTL` checks the lifetime of a successful write.

The failing configurations sample time before the row or unique index wait.
The passing model treats locking and any retry after an insert conflict as one acquisition.
It assumes acquisition succeeds and does not bound commit latency.
`TestPostgres_KVRowWait` exercises actual row locks, insert conflicts and rollback.

## Key expiry during SQL connection waits

`kvwait` models one statement that runs before, at, or after the expiry of key a.
Key b remains live.
The caller acquires a connection and runs the statement in one step.
The model excludes row lock waits and commit latency.

The failing configurations sample the clock at request arrival.
They show an update or delete accepting an expired version, a rejected create, an expired list entry, a wrong overwrite version, and a shortened TTL.
The passing model checks expiry at connection acquisition.
`TestKVConnectionWait` covers all six cases with an exact clock boundary in SQLite.
`TestPostgres_KVWait` checks write, delete, and list on a single-connection pool.

## Queue visibility during SQL connection waits

`queuewait` models one operation, a one-tick delay and up to three ticks of waiting.
The lookup uses the time when a worker acquires the connection.
The lease deadline starts after the batch read.
The model treats writing the batch and committing as one step.
It does not bound commit or network latency.

`Visible` catches a worker that skips an item already due when it acquires the connection.
`FullWindow` checks the deadline against the time of the write.
Four failing configurations use the request arrival time for lookup, initial delay, lease expiry or retry delay.
The `row` configuration starts the retry delay after acquiring a connection but before locking the leased row.
A lock wait then consumes part of the delay and violates `FullWindow`.
`TestPostgres_QueueWait` checks the stored deadlines against the time just before the connection or row lock becomes available.
`TestQueueConnectionWait` holds the only SQLite connection and checks both sides of the deadline.

## Concurrent enqueue

Two writers use the same queue and deduplication key.
An insert can commit or abort.
A consumer can settle a message after commit.
`OneActive` permits at most one unsettled message.
`DurableID` requires each successful call to return an ID that committed.
Settlement permits reuse of the key.

The `race` configuration lets both writers miss the same lookup.
The `snapshot` configuration serializes writers but lets the second writer read a snapshot from before the first commit.
Both violate `OneActive`.
The passing model serializes the lookup and insert and reads a fresh snapshot after the lock.

## Dead-letter lookup

`dlqlookup` checks a stable queue of five records, one missing ID and a legacy scan limit of four records.
A current store filters by ID in one request.
The router checks the returned ID because a legacy store ignores the filter.
The legacy scan guarantees retrieval only within the scan limit.
See `TestDLQShowBeyondScanLimit` and the shared `DeadLetterByID` conformance test.

- The scan variant omits the ID filter and violates `Reachable`.
- The first variant trusts an unrelated result from a legacy store and violates `Exact`.

## Batched dead-letter redrive

`dlqredrive` models five selected IDs and a two-ID request limit.
Another operator can remove IDs before each response.
A failed request may have changed the queue even when the response was lost.
`Complete` checks that successful completion leaves no selected IDs in the dead set.
The model excludes new delivery failures that return a message to the dead set.
See `TestDLQCLIRedriveLargeQueue` and `TestDLQCLIRedrivePartialFailure`.

- The size variant submits the entire list and violates `Fits`.
- The count variant counts submitted IDs and violates `Accurate`.
- The continue variant sends another batch after failure and violates `NoFurtherWrites`.

## Function attempts after worker loss

`asyncattempts` checks each function limit from one through the queue limit of three.
A lease can expire before or after the function call.
The model allows one explicit redrive and excludes concurrent stale receipts, which the queue model covers.
`WithinLimit` checks the attempt number at dispatch.
`BoundedCalls` checks the total calls between redrives.
`CanLease` checks that a queued message still has a store attempt available.
See `TestFunctionAttemptLimitAfterLeaseExpiry`.

- The expiry variant ignores the function limit on dispatch and violates `BoundedCalls`.
- The redrive variant keeps the old lease count and violates `CanLease`.

## Async lease timing

`asynclease` models a six-tick lease with two ticks reserved for settlement.
A reply can arrive before or after a second worker claims the message.
Delivery honors cancellation at the deadline.
The model stops at settlement or a skipped call.
The queue model covers stale receipts.
See `TestLeaseReplyConsumesDeliveryBudget` for the memory queue and delayed replies.

- The reply variant restarts the delivery budget after the reply and violates `NoOverlap`.
- The late variant starts a call with an expired deadline and violates `HasBudget`.
- The reserve variant leaves only one tick for settlement and violates `RoomToSettle`.

## Async version pins

`asyncpin` models one queued call to v1 after the live function moves to v2.
A router can miss the v1 route while v1 still exists.
A redirect from v1 ends the current HTTP attempt.
The dispatcher can schedule a new attempt under the retry policy.
See `TestHTTPDelivererReturnsRedirectToDispatcher`.
Only a marked route miss and a direct API read that confirms deletion permit a call to v2.
A live version or a failed read keeps the pin for retry.
The model checks one retry after recovery and assumes version names are stable.
It excludes ambiguous network failures after execution.

## Archive listing during concurrent deletion

`archivelist` models directory enumeration followed by two metadata reads.
One archive may disappear before or after its metadata read.
The response must still include the stable archive when storage is available.
A missing storage directory or a permission error must produce an HTTP error.
The model permits a deleted entry to appear if the walker already read its metadata.
It excludes failures while writing the HTTP response.

## Local archive publication

`archiveput` models writing a temporary file, validation, close, cancellation and rename.
The storage service checks the upload size.
The package CLI checks a declared digest before replacing a file.
The destination may already contain a completed archive.
Until publication, readers must see the previous state and temporary files must stay private.
Failures must remove the temporary file without replacing the destination.
The model assumes same-directory atomic rename and successful cleanup.
It excludes process crashes, power loss and S3 uploads.

## Upload retries

`uploadretry` models two attempts to send a build artifact to storage.
An unsuccessful attempt must leave the source available and must preserve a sibling archive.
The recorded digest must describe the bytes sent even if the source changes during acknowledgement.
The model treats distinct contents as distinct digests.
It excludes server-side deduplication and a lost reply after a successful upload.

## Spec archive selection

`specfiles` checks every subset of three files after glob expansion.
An exclusion can match one file or the parent of another file.
An excluded directory must leave its similarly named sibling intact.
The CLI must reject an empty selection and remove temporary archives when apply returns.
The model assumes a stable directory tree and successful file removal.
It excludes glob parsing, symbolic links and process crashes.

## Saved archive paths

`specpaths` models repeated saves of the same pattern and a subsequent project move.
A sibling directory shares the project name prefix.
Another directory matches the project name if brackets are interpreted as a glob.
The CLI must reject sibling inputs, reuse matching declarations and resolve the saved pattern under the moved project.
The model checks lexical paths and excludes symlinks and concurrent filesystem changes.

## ZIP publication

`zippublish` models one literal source, a similarly named sibling and a previous ZIP.
The writer stages the replacement and checks both ZIP finalization and file close.
A read, write, close or rename failure must preserve the previous ZIP.
The model assumes atomic rename in one directory and successful cleanup.
It excludes process crashes, competing writers and cancellation after the final check.

## Archive reuse

`archivereuse` checks a local file against one live Package reference.
The object must exist in the configured storage backend, permit shared access and have a matching declared digest.
Both new uploads and reused references must point to StorageSvc.
A direct AWS bucket URL cannot identify a private S3-compatible endpoint.
An old direct reference therefore requires a new upload on the next spec apply.
The model treats the storage service name and archive ID encoding as correct.
The model assumes that the storage response is accurate and that the object remains unchanged after lookup.
It does not verify the stored bytes or model failures during upload.

## Archive downloads

`archivedownload` models a read failure after the HTTP response starts.
The server must abort that response so the client detects truncation.
The client must check the copy, file close and cancellation before publishing.
A competing writer can create the destination at any step before publication.
The model assumes a filesystem with atomic hard links and excludes process crashes.

## Archive cleanup

`archiveprune` checks one candidate during a storage scan.
The pruner skips recent uploads and reads Package references after the scan.
It checks for cancellation before deletion and uses one goroutine for both operations.
The model checks that an old orphan is removed when the scan finishes without cancellation.
It excludes references added after the Package read and cancellation during a backend delete.

`prunescope` checks a scoped or legacy archive in two namespaces.
Dynamic and cluster modes must read both namespaces before deletion.
Static mode must preserve scoped archives outside its configured set.
The model assumes legacy references in static mode belong to configured namespaces.
A failed list must stop deletion in every mode.

`archiveref` checks all pairs of source and deployment references for one old object.
A storage service ID or a direct S3 URL for that bucket and key keeps the archive.
An unrelated bucket or key must not prevent removal.
The model uses URL categories.
The Go tests check parsing, endpoint matching and escaping.

`s3scan` models two pages of old objects, including two unreferenced archives.
The scan must exclude sibling directories, folder markers and unrelated keys.
A failed or cancelled scan must leave every object intact.
The model assumes the configured prefix is reserved for Fission archive names.
It does not model rollback of a delete already accepted by S3.

## Cold start ownership

`coldowner` checks a router snapshot that waits for a pod to load.
An update, deletion, replacement or version retirement can occur during that wait.
A successful load must still match the Function UID and generation at validation.
A retained version can use its own generation after the live Function changes.
The model ends at validation and excludes changes between separate API reads or after the check.

## Build log retention

`buildlog` models a builder reply and a Package status update with a budget of three symbols.
A legacy builder sends all output.
The manager can append one symbol before it saves the status.
The model checks both size limits and preservation of short logs and the last builder diagnostic.
The diagnostic guarantee assumes that the extra message fits alongside the diagnostic and truncation notice.
The model excludes JSON encoding and the size of other Package fields.

The implementation retains up to 128 KiB including a notice when earlier output is omitted.
`TestBuildLogTail` checks UTF-8 boundaries and the full pod stream.
`TestPackageStatusBoundsLegacyBuildLog` exercises the status write with an oversized reply.

## Build command output

`buildpipe` models a command that writes two stderr chunks before its final stdout chunk.
One chunk fills the pipe.
The parent drains a shared pipe and waits for the command before returning.
`CanFinish` checks that the command can make progress without external cancellation.
`Joined` checks that the parent has waited and drained all written chunks on return.
`Stopped` checks cancellation, which the model treats as an immediate process exit.
The model excludes descendants that leave the process group, I/O errors and a blocked pod log sink.
`TestBuildOutput` exercises the real pipes.
`TestCancelBuildProcessGroup` checks that cancellation also closes the child's output.

## WebSocket events and idle eviction

`wsevent` models a cached pod and a previous pod with the same name.
The start, close and reconnect events can arrive repeatedly and in any order.
The model assumes distinct source times and checks the latest delivered event for the current UID.
It does not guarantee delivery, including during executor startup.
If two timestamps are equal, the Go implementation keeps the connection active.

Closing the last WebSocket releases its hold.
Only the idle reaper can evict the pod in this model.
It must check both the request count and the hold again under the pool lock after the scan.
The model abstracts other retention checks and does not cover forced deletion.

## Runtime specialization retries

`directload` models the CLI and image-volume paths that bypass the fetcher.
A Docker proxy can accept a connection before the runtime listens.
Only a server-wide OPTIONS probe can retry after a lost reply during that startup window.
A failed dial can retry a load, but a delivered request can already have taken effect.
The model checks one invocation with two attempts per stage.
Negative controls skip the probe, stop after a probe failure, replay a lost or redirected request, or accept an HTTP upgrade.
The ordinary Node.js runtime confirms an installed function with 202.
The model excludes environment injection, which requires a separate acknowledgment.
Independent callers and retries inside intermediaries are outside this model.

`specializeretry` follows one executor request through at most two fetcher attempts.
The runtime startup budget is two abstract ticks.
A dial failure can consume a request body without delivering it.
`CompleteBody` checks that the next dial receives the original payload.
`InBudget` stops new attempts at the startup deadline.
The deadline covers dialing and backoff.
Once connected, the caller controls how long the runtime can load the function.
`SingleLoad` counts a connected request as delivered, including when the client loses the reply.
`PreparationRetry` checks that a transient preparation error still permits another attempt.
This model excludes independent executor calls, image-volume pods that bypass the fetcher and retries by intermediaries.

The fetcher returns `X-Fission-Specialize-Retry: before-load` on preparation errors.
An updated executor retries transient responses only with this signal.
An older fetcher cannot supply the signal, so an updated executor stops on its HTTP errors.
Upgrade both components to retain preparation retries and prevent duplicate runtime calls.
This change leaves archive fetch and upload retries intact.
`TestSpecializeRuntimeRetry` checks the timer and both wire formats.
`TestSpecializationReplay` checks client retry decisions.
`TestSpecializeRetryProtocol` exercises both loops over HTTP.

## Fetcher restart

`fetchrecovery` models a fetcher restart while the pod volume survives.
The fetcher takes a nonblocking exclusive lock before it writes the directory name into a marker.
After cleanup, the fetcher explicitly unlocks the marker before closing it.
A forked child can otherwise retain the lock until it executes a new program.
After a crash, recovery assumes all descriptors sharing the lock have closed.
`TestFetchRecoveryInheritedMarker` holds a duplicate descriptor across the explicit unlock.
Startup skips live requests and directories without a matching marker.
It checks that the marker in the directory still identifies the locked file before removing payloads.
`Protected` checks that cleanup leaves active, unrelated and replaced payloads alone.
`Recoverable` checks that the marker survives until all temporary payloads are gone.
`Reclaimed` checks that a completed scan removes stale payloads.
`Progress` checks that a scan cannot get stuck before completion.
The model permits another restart between removals.
It assumes successful filesystem operations, cooperating fetchers and a filesystem that supports advisory locks.
It excludes host failure, power loss, empty directories and unmarked files from older images.
A filesystem without supported locks gets normal deferred cleanup only.
`TestFetchRestart` exits a child process during a download and starts a new fetcher on the same volume.
`TestFetchRecoveryOwnership`, `TestFetchRecoveryAfterPartialCleanup` and `TestFetchRecoveryReplacedDirectory` check the file operations at the modeled boundaries.

## Overlapping archive downloads

`fetchstage` starts after two requests miss the same destination in one fetcher.
Both have an open file descriptor.
A rename changes the visible path and leaves an open writer attached to the same file.
`StableBytes` checks that a late write cannot change an already published file.
`FirstWins` checks that the first publication remains visible.
`Released` checks cleanup on return, including a download or extraction failure.
`Progress` rules out a state with unfinished calls and no possible next step.
The model assumes successful cleanup and excludes process crashes, external volume writers and removal of the published file.
`TestFetchOverlappingDownloads` completes the retry between reads of the original response.
`TestConcurrentFetchPublication` races eight publishers.
`TestFetchStagingCleanup`, `TestFetchChecksumFailure` and `TestFetchOCIPublishFailure` check the volume after real file operations.

## Build files

`buildfiles` checks the names used by the fetcher and builder for Package names up to 253 bytes.
The manager keeps at most 63 bytes and appends a hyphen and a 36-byte UUID.
The temporary sibling models older fetcher images.
`Fits` checks both the temporary file and the deployment name at the old and new length boundaries.
`TestBuildAttemptAPI` exercises the API server with a 253-byte Package name.
A second attempt can stage files before, during or after cleanup.
`Preserved` checks that cleanup leaves those files in place.
`Rejected` checks that invalid requests leave the first attempt intact.
`Clean` checks that successful cleanup removes both source and temporary files.
The model assumes distinct generated UUIDs and successful file operations.
It permits a retry after either removal and makes no guarantee that a client will retry.
`TestBuilder/CleanHandler` checks the HTTP query and `TestDeletePackageFiles` checks the filesystem operations.

## Plugin discovery

`pluginorder` enumerates all 24 scan orders of four executables.
Two share a filename, a third declares the same plugin under a different filename, and a fourth declares a different plugin.
All four advertise one shared alias.
`Once` checks that discovery probes only one copy of the shared filename.
`Direct` checks that the metadata winner agrees with direct execution.
`Alias` requires the first eligible plugin in search order after resolving name collisions.

The `shadow`, `last` and `early` controls probe a hidden copy, overwrite a matching name and select an alias too early.
The model assumes stable files and successful metadata requests.
The Go tests also cover repeated directories and canceled discovery.

## Local source watches

`localwatch` checks that the last edit reaches the runtime after changes stop.
It models three edits, two new directories and a debounce interval of two ticks.
A pending notification during startup represents an event queued before the CLI starts consuming events.
The model assumes startup finishes, timer ticks progress, file registration succeeds and reloads succeed.
The four faults subscribe late, discard a directory event during debounce, ignore queue overflow or let unrelated files delay a reload.
`localreload` covers failed reloads separately.

## Local function reloads

`localreload` models repeated builds with two temporary directories.
A failed build discards the candidate while the previous runtime continues to serve.
A failed launch allows restoration to succeed or fail before the next edit.
Only a retained running container needs a staging directory on exit.
The `cancel` fault leaves a created container after cancellation during the initial start.
The `bindings` fault keeps Secret and ConfigMap directories on failure when `--keep` is set.
The other four fault cases reuse a live directory, lose cleanup on error, remove the previous version too early or retain files after recovery fails.
The model assumes successful container stop and file removal.
It excludes user-owned directories mounted directly.

## Local builder approval

`localbuilder` models two images and a tag that can change between validation and launch.
Only one image approves the custom wrapper.
The `host` fault accepts approval from the host.
The `tag` fault starts the current tag after checking a different image.
Both violate `ImageApproval`.
The model assumes immutable image IDs and groups the standard commands into one case.
Go tests cover the individual command strings.

## CLI package updates

`pkgcommand` starts with a CLI snapshot and permits up to two competing writes.
A package update saves the spec and uses the returned generation for the status write.
A rebuild requires a failed package.
A function update checks the original package reference including its resource version.
The model treats these as separate operations.
`CurrentTarget` compares the decision at commit with the current object.
It also checks that unrelated changes can still succeed.
The model excludes deletion, retries after exhaustion and atomicity across resources.

## Prebuilt deployment recovery

`prebuilt` models a failed source package that receives a prebuilt deployment through Git or the CLI.
The CLI can also change the environment in the same request.
The package must become ready without a build, unless a later source revision supersedes the deployment.
The model treats a guarded status write as atomic.
It excludes propagation to individual Functions and storage failures.

## Partial runtime image rollouts

`envroll` models two live functions with stable selectors and a shared environment.
One function overrides CPU and the other inherits the environment default.
Each pass visits both functions in either order.
A function read, a deployment write, or a concurrent scale can interrupt one update.
On retry the controller sees either the same target or a new generation that restores the original image.
The model checks the resulting images, isolation of resource settings, preservation of scale changes and absence of duplicate writes.
It assumes the retry succeeds and the executor retains its live function cache.

## Environment reference namespaces

`envscope` models a package and a function that reference the same environment.
The builder, the CLI deletion check and the newdeploy image update must agree on the namespace.
The model allows one failed list and one edit between the list and the live function read.
An image update must skip a replacement, a function pending deletion, or a function that changed executor or environment.
The deletion check covers references visible at list time.
It cannot prevent a new reference after the list.

## Package reference namespaces

`pkgscope` models two namespaces with a package of the same name.
An omitted namespace must resolve to the function's namespace for reads and package events.
An explicit foreign reference must stay distinct so validation can reject it.
The builder checks the live reference again before it writes status.

## Deployment readiness

`deploymentready` starts with a successful build and replaces it with a supplied deployment or removes the last archive.
It checks that the Package records its new generation and that an empty Package cannot advance a Function reference.
An opted-out Function keeps its stamp during deployment.
The CLI may already have advanced a reference before the controller records the content hash.
The controller must then report Package readiness without replacing current executor evidence that the Function serves requests.
A superseded status write or a later reference change must prevent publication to that Function.
Eight negative checks remove one safeguard each.
The model assumes successful Function status writes.
The `readinessdelivery` model covers interruptions after the Package commit.
`TestDeploymentReadiness`, `TestDeploymentRemoved`, `TestRollbackDuringHashCommit` and the deployment edits in `TestFunctionPublicationAPI` exercise these cases.

## Recovering Function readiness

`readinessdelivery` starts with a committed deployment and three Functions.
Two reference the controller and CLI versions of that deployment.
The third references another version.
One controller crash and one failed status write can interrupt delivery.
A newer Package commit can race the acknowledgment of the first.
The model checks that the controller skips unrelated references and completed writes.
After the queue drains, both eligible Functions must report the latest result.
Weak fairness for controller work implies eventual completion under these bounds.
Seven negative controls remove persistence, recovery, retry, version checks, CLI coverage or duplicate suppression.

The controller sets `FunctionReadinessPending` in the same status write as the Package result.
It clears the condition with a resource version precondition after updating the Functions.
The model assumes the current CRD and fixed Function identities.
It excludes edits during individual writes and persistent API failures.
Older CRDs can prune `readinessReferenceVersions`.
On those clusters, the original worker can use its Function list, but a restarted worker skips success updates without a verified reference.
Failed builds do not advance references and use the live list of dependent Functions.
`TestResumeReadiness`, `TestResumeReadinessOwnership` and the recovery case of `TestFunctionPublicationAPI` exercise these paths.

## Interrupted package rollback

`pkgrollback` checks two Functions, a deployment change, an optional rollback and at most one controller crash.
The rollback has the original content and a new resource version.
A status write can change the resource version without changing content.
The controller records the target before it updates either Function.
It clears the pending state and records the content hash in one status write.
The model checks that partial updates remain recoverable and retries avoid duplicate rollouts.
With weak fairness for controller work, TLC also checks that reconciliation eventually settles.
The model assumes one active reconciler, the current Package CRD and eventual API availability.
It excludes opted-out Functions, concurrent edits to the Functions and source builds.

## Package build results

`packageinit` starts when the builder observes a deployment with empty status.
It models a competing status writer, one deployment edit and a change of ownership.
A stale write must retry against the current Package.
The first observed deployment remains the baseline for the next reconciliation.
The model assumes delivery of the edit event and successful reads after a finite number of conflicts.
It does not cover a restart before the baseline is persisted.

`buildresult` follows one build from completion to its final Package write.
Success writes the archive and then the status.
Failure writes only the status.
A source or deployment edit, replacement UID, new build request or resumed attempt can occur before either read or commit.
A resumed attempt has the same Package UID, inputs and running status.
The manager compares the attempt ID and generation before each write.
A deployment edit changes generation even when the source hash stays the same.
With an older CRD that drops this field, any change to the running Package resource version requires a fresh reconciliation.
A successful archive write supplies the version for the final status update.
A resource version conflict forces a fresh read.
`CurrentBuild` checks each write separately.
`ChangedInputRetried` and `NoSpuriousRetry` check the choice to requeue.
The model assumes one concurrent change and excludes function updates and external storage.
It does not prove that the next build succeeds.

## Recovering an alias decision

`aliasresult` separates the terminal alias update, the history observation and the rollout status patch.
The alias carries a `fission.io/canary-result` annotation identifying the rollout, trigger and resulting alias by UID and generation.
After a restart the controller can recover the decision from the matching terminal alias without shifting traffic again.
A new rollout cannot reuse that decision.
An observer waits for the status patch separately from history.

The model covers one restart and assumes the annotation survives.
It excludes competing rollouts, deliberate annotation edits and weighted HTTPTriggers without aliases.
`Isolated` concerns recovery of the previous decision only.
A new rollout can proceed independently.

## Canary rollout decisions

`canaryreset` models a terminal rollout when the spec event arrives before or after a status reset.
A reset must schedule the first step.
A progress write must leave the next step to the timer.
A status retry must preserve a replacement, a newer generation, an abort or an already recorded result.
The model assumes event delivery and an uninterrupted CLI between the two writes.
It excludes unrelated queue events and covers only the first weight shift.
See `TestCanaryRearmAfterSpecEvent` and `TestCanaryUpdateConflict`.

`canarystep` starts after a metrics query.
A writer can replace the target, edit its spec, start deletion, mark an alias as managed, abort a rollout, or update unrelated metadata.
It can do so before the controller reads the target again or between that read and the write.
A revision conflict returns the controller to the read step.
`CurrentDecision` prevents writes to a changed target.
`Progress` requires a write when only unrelated metadata changed.

The model bounds interference to one write and assumes the API is available.
It checks each target separately.
A rollout, its trigger and its alias cannot be updated in one Kubernetes transaction.
The controller rechecks the dependencies before the target write, but a dependency can still change after that check.
The model excludes process crashes between traffic and status writes.
`TestCanaryChangedTrigger`, `TestCanaryChangedAlias`, `TestCanaryLateStatus` and `TestCanaryStatusConflict` exercise the Go implementation.

## Router address ownership

`addressowner` models one namespace and name with two UIDs, two generations and a pinned version.
A handler can hold generation one while a fresh read selects generation two.
A pinned caller can arrive while the live lookup is in progress.
A delayed invalidation can follow a replacement.
The address must be stored under the identity actually sent to the executor.
A replacement cannot reuse the previous address or lose its entry to the previous owner.
A pinned follower must find its own result after successful publication.
The model assumes successful RPCs and excludes cache expiry, pool admission and network errors.
`TestAddressOwnerReplacement`, `TestAddressOwnerPinnedFlight` and `TestAddressOwnerRefresh` cover these cases in Go.

## MCP status conflicts

`toolstatus` models publication after a name handoff.
A second contender can displace the winner before its status write succeeds.
Each Function can encounter one write conflict.
Once the queue drains, only the current winner may report exposure.
The model assumes one registry and eventual processing of queued work.
`TestToolStatusConflict` injects a conflict and retries with and without a change of ownership.

## Replacing an HTTPTrigger

`triggerowner` starts with route A.
Trigger B reuses the namespace, name and generation of A.
The model interleaves one stale reconciliation with replacement and a late delete by UID.
A stale read before replacement must fail its final ownership check.
A stale read after replacement must fail cache verification.
Only B may remain in the table and its reverse indexes after replacement.
The model assumes a current cache on verification and excludes name-only deletes, unresolved routes and mux publication.
`TestTriggerReplacementWithoutDelete` checks cleanup and delayed writes.
`TestIncrementalTriggerReplacement` checks both paths on the rebuilt mux.

## Refreshing alias handlers

`aliasrefresh` keeps both version snapshots fixed.
It varies the live Function's sticky key and the UID of an alias whose replacement changes the traffic split.
Both listeners must use the current settings after event processing or a full resync.
The model assumes successful cache reads and one settled change.
It excludes overlapping reconciles, hash collisions, and request scheduling.
`TestAliasHandlerRefresh` exercises both update paths.
`TestAliasStickyStability` switches the live query parameter on a cluster with two keys that select different versions.

## Alias resolution and environment changes

`aliasdrift` checks both orders of an environment update and the first resolved target reaching the alias cache.
A name pin permits the environment watch to enqueue immediately from the spec.
A digest pin requires another reconciliation when the resolved name becomes visible.
Once both events arrive and the queue drains, the alias must report the changed generation.
The model separately checks that an outdated status patch cannot overwrite a concurrent target edit.
It assumes a visible version snapshot, successful cache reads and delivery of both events.
It excludes permanent watch failures and changes to multiple environments.

## Version ownership during alias resolution

`aliasowner` starts with a name or digest pin to version 9 of Function A.
Function B reuses the name and has version 1 with the same digest.
The model also checks deletion without replacement.
A positive resolution must belong to the live Function.
A digest pin must find B's version even when A's sequence number is higher.
A failed lookup retains the previous version name with a false condition.
The model assumes a successful reconciliation after each delivered event.
It excludes secondary traffic weights and garbage collection.
`TestAliasResolutionAfterFunctionReplacement` covers both pin types.
`TestAliasOwnerAppears` checks the Function watch mapping.
`TestRouteFunctionRecreation` checks a retained snapshot on a cluster.

## MCP reconciliation order

`toolqueue` splits each update into a target read, a registry write, and SDK publication.
One Function event and one alias repoint can arrive in either order before the first read,
or the repoint can arrive during or after the Function update.
Once both events finish, the registry must contain the final target and the SDK must agree.
The model assumes successful reads and writes on one replica.
It permits transient differences during publication and excludes retries and shutdown.
`TestAliasRepointDuringFunctionRead` pauses a version read and repoints the alias to a snapshot without a tool.

## MCP tool aliases

`toolalias` starts with a tool from a resolved alias.
One reconciliation follows a possible Function replacement, alias change, or target change.
A missing target permits reuse of the snapshot only for the same Function UID and alias.
Otherwise the live Tool configuration supplies the fallback.
A known target from another Function or a snapshot without Tool settings requires withdrawal.
The model treats reconciliation as atomic and excludes API failures and tool name conflicts.
`TestAliasToolOwnership` checks registry and condition updates.
`TestAliasToolWithdrawalAndRecovery` checks the SDK tool list over HTTP.

## Function creation during trigger lookup

`routewake` interleaves a trigger lookup, dependency registration and a second lookup with one Function creation.
The cache exposes the Function before the router processes its create event.
The router must admit the route without a periodic resync.
Removing the second read loses a create event before registration.
Removing the index loses a create event after both reads.
`TestIncrementalCreateDuringLookup` checks the first race.
`TestIncrementalFunctionCreatedAfterTrigger` checks the second.
The model assumes a stable trigger and successful cache operations.
`TestIncrementalLookupSkipsChangedTrigger` separately checks deletion, replacement and edits before recovery.

## Route ownership after Function replacement

`routeowner` starts with live and pinned routes.
The Function disappears or a replacement takes its name at the same generation.
An event or a resync must refresh both live handlers and remove the old version and alias routes.
A suffix already registered for the new UID must survive the old owner's cleanup.

The model assumes a settled informer snapshot for each pass.
It excludes concurrent writes during the pass and the time before the mux swap.
`TestRouteFunctionRecreation` covers deletion, combined events and resync.
`TestReplaceSameGenerationHandlers` checks handler swaps.
`TestOwnedFunctionKeepsNewSuffix` checks the ordering of route registration and cleanup.

## Cleaning up a failed claim

`claimcleanup` follows a claimed pod after failed specialization,
or an Istio target that must retire before the next claim.
A replacement can take the name before the first delete or during a retry.
Each delete must retain the UID of the observed pod.
If the UID changes, Istio must stop and list the targets again on the next request.

The model permits one transient failure or one lost response.
It treats an accepted deletion as removal and excludes termination grace and Service propagation.
`TestFailedClaimCleanup` checks cancellation and retries.
`TestIstioClaimCleanupConflict` checks that a conflict stops specialization.

## Cached pod addresses

`podaddress` starts with a listed pod and a cached address.
A replacement can reuse its name and IP before adoption or after the cache entry is created.
Adoption must check the listed UID.
On a cache hit the executor must check the UID again, including for Istio.
Direct routes must also match the full host and runtime port.

The model represents a ready pod at the time the informer snapshot is read.
It excludes informer lag and changes after the read.
`TestAdoptPodReplacement` checks the ownership patch.
`TestPoolAddressIdentity` checks cached addresses and pod replacement.

## Publishing a specialized pod

`podpublish` starts after specialization, with the worker holding the original pod UID.
An exclusive claim sets the `fission.io/serve-pending` annotation.
The worker tests the UID and pending annotation before it adds the address and routing label.
Publication and drain each remove the annotation in the same operation as the label change.
A shared pod skips exclusive claims and idle drainage, so only its UID guards publication.

The model includes a transient failure and a retry after a lost response.
It excludes persistent API failures, restarts and older executors that lack these checks.
`TestPublishPod` covers a replacement and a drain between attempts.
`TestDrainPodIdentity` checks that the reaper revokes publication when it removes the label.

## Idle pod drainage

`podshutdown` models the time available to the runtime and fetcher after their generated preStop hooks.
The Kubernetes [termination grace period](https://kubernetes.io/docs/concepts/containers/container-lifecycle-hooks/) includes preStop.
For a budget of at least two seconds, Fission reserves half the period rounded down, up to ten seconds, for shutdown.
A one-second budget goes entirely to shutdown.
Zero disables the hook.
For example, a 90-second pod gets an 80-second sleep.
If the final pod spec overrides that budget to six seconds, both containers sleep for three seconds.
The model covers both hook completion orders, with no scheduling delays or user-defined hooks.
It checks the generated configuration and cannot guarantee how quickly an application will exit.

`idledrain` follows a cached pod UID through immediate deletion or a drain grace period.
A replacement can take the same name before the label patch, during the grace period,
or before a retry.
The original UID must guard every write.
The resource version can change when the executor removes the routing label.

The model allows one transient delete failure and assumes the cached reference includes a UID.
It excludes executor restarts and concurrent writes to the original pod.
`TestDrainPodIdentity` checks the patch, grace period and delete requests with a virtual clock.

## Startup cleanup

`executorsweep` starts with two objects from an old executor.
Each object can change once between the list and its deletion.
An update changes the resource version.
A replacement also changes the UID.
The reaper must preserve a changed object and continue to the next object after a conflict.

The model assumes the API accepts each delete with matching preconditions.
It excludes API outages and the later collection of objects skipped on conflict.
`TestCleanupOrphanedConcurrentChange` exercises the shared cleanup loop with Services.

## Service adoption after downtime

`serviceadoption` starts with one headless Service listed by the new executor.
It checks that startup keeps a live Service, removes a confirmed orphan,
and leaves a Service unchanged if an owner lookup fails.
A concurrent update or replacement invalidates both writes.
The model treats owner identity as a single lookup.
It excludes further owner changes, retries and startup with adoption disabled.

`TestAdoptFunctionServices` checks owner identity across namespaces and preserves a pinned generation.
`TestPoolWarmSurvival` checks a live Service and a missing version across an executor rollout.

## Background Service publication

The `servicepublish` model follows one Function UID and version through two generations,
an older retry, deletion and a delayed request.
The new generation must get its own publication attempt inside the previous debounce window.
An old failure must preserve that attempt, and an old worker must not reverse a completed selector update.
Cleanup waits for an active write before it lists Services.
A worker that starts later must check that the Function still exists.

The model covers a single executor and assumes successful API operations apart from the modeled failure.
It excludes leader changes, ambiguous write timeouts and EndpointSlice propagation.
`TestServiceAttemptHistory` checks concurrent claims with Porcupine.
`TestServicePublication`, `TestServiceAttemptFailure` and `TestServiceCreateConflict` exercise the worker.
`TestPoolmgrFunctionEndpointSlice` checks the published selector after a code update in Kubernetes.

## Tenant pods and Services

The `poolplacement` model checks a default namespace and a tenant namespace,
with and without a dedicated namespace for default workloads.
Environment cleanup must find the specialized pod in the pool namespace.
An Istio Service must use that same namespace even if the Function omits the Environment reference namespace.
Deletion must check the Function UID and preserve a replacement Service or a changed selector.
The model combines a new Service UID and an updated resource version into one replacement event.
It assumes successful reads and excludes propagation delays and selector repair.
See `TestPoolPlacement`, `TestPoolServiceDeletion` and `TestDynamicTenantLifecycle`.

## Confirmed slots after router termination

Set executor.reapRouterAdmissions to true in Helm to enable this check.
It defaults to false because the executor needs permission to get pods/status in the release namespace.
This permission can return Pod details for any named Pod in that namespace.
Routers include the Pod name and UID when confirming a slot.
The executor checks outstanding owners every 30 seconds.
It reads each distinct owner once per pass outside the pool lock.
It requires the original UID and the router service label.
A Failed or Succeeded Pod with a terminated router container releases all its confirmed slots.
For a running Pod, only an exact nonempty process marker in the current or last router termination message releases that process's slots.
Only admission IDs from the snapshot can be returned.

With the default File policy and /dev/termination-log, the router writes a fresh public marker to the empty kubelet file at startup.
The router includes that marker in each confirmation.
If the file is missing, nonempty or unwritable, recovery still works for terminal Pods.
A custom path or log fallback policy disables the marker.
A second restart before the next check can replace the previous termination message.

The check assumes accurate Kubernetes status and trusted router identity.
A missing Pod, a replacement UID, an API error or a restart without matching process evidence leaves the slot unchanged.
A Pod that disappears before the check may leave a slot occupied.
The check cannot prove that application code stopped when its caller exited.

The routerexit model starts with a snapshot and interleaves release and reuse with the status read.
NoForeignRelease protects the next request and any owner without terminal evidence.
TerminalRecovered applies only to a completed check with terminal evidence.
RestartRecovered checks the matching process after a restart.
See TestRouterAdmissionOwner, TestRouterContainerRestart, TestRouterProcessMarker and TestAdmissionWireContract.

- The restart variant ignores matching termination messages.
- The process variant frees the replacement process on seeing the previous exit.
- The empty variant accepts an empty marker as proof of exit.
- The disabled variant leaves an observed terminal owner charged.
- The unknown variant treats incomplete evidence as proof of exit.
- The uid variant accepts terminal status for a different Pod.
- The reuse variant frees a later request at the same address.

## Router shutdown and executor slot returns

The router gives both HTTP listeners and background executor releases one drain window.
At shutdown it starts the deadline before waiting for the listener group.
A handler registers each release before returning.
This includes cleanup after a failed admission confirmation.
After the listeners return, the router waits for outstanding releases until the original deadline.
The manager allows at least 30 seconds and reserves five seconds beyond the HTTP window for its own shutdown.

The routerdrain model has two ordinary handlers, one upgraded connection and three abstract time steps.
The router tracks the upgrade before the proxy hijacks the connection.
It stops tracking the handler after it registers the slot return.
NoEarlyExit prevents exit while a handler or release is pending before the deadline.
OneBudget prevents granting releases a new drain window after the listeners return.
Terminates checks eventual exit with fair clock ticks and exit scheduling.
The model excludes forced termination and network delivery guarantees.
See TestWebSocketShutdownDrain, TestListenerReleaseDrain, TestListenerReleaseDrainDeadline, TestRouterManagerDrainBudget and TestFailedConfirmationDrain.

- The manager variant stops the manager before the HTTP deadline.
- The upgrade variant ignores the hijacked connection during shutdown.
- The untap variant fails to join slot returns.
- The cleanup variant fails to join confirmation cleanup.
- The reset variant starts a second timeout after the last handler returns.

## Batched router liveness updates

The first update starts a worker that sends one batch every five seconds.
The worker swaps the pending map before the RPC so producers can keep recording updates.
The same five-second budget covers the HTTP request and retries.
On completion the worker checks for new updates under the producer lock.
It exits when the map is empty.

The tapbatch model explores three updates to two addresses with a silent executor.
It splits the retirement decision into two steps to test a producer arriving between them.
SingleFlight limits outstanding batches to one.
BoundedWait checks the result of a timeout event.
HasWorker protects queued updates during retirement.
With fair ticks, timeout events and retirement, Quiesces checks eventual worker exit.
The model assumes transport cancellation works and does not guarantee delivery.
See TestTapBatchDeadline and TestTapWorkerHandoff.

- The stall variant leaves a silent call outstanding after its deadline.
- The overlap variant starts a second batch while the first is outstanding.
- The retire variant loses a wakeup by retiring from an outdated empty check.

## Pool address confirmation

The router sends X-Fission-Confirm-Admission with value 1 alongside X-Fission-Admission.
An upgraded executor returns one JSON object with the address and ID.
The router must receive a successful POST /v2/confirmAdmission response before dialing.
This adds one internal round trip for pool address RPCs.
Router-local admission skips this exchange.
An executor that returns a plain address uses the earlier protocol described below.

The executor schedules a timeout 30 seconds after binding the ID.
The timeout returns the slot only while it is pending.
Confirmation and expiry serialize under the pool lock.
Confirmation retries succeed for a confirmed ID and fail after release.
A confirmed long-running request has no expiry timer.
After a failed confirmation the router sends an independent UnTap in case only the reply was lost.

The slotconfirm model separates timer scheduling from callback execution.
NoOrphan checks the result after timeout or cleanup.
OwnBeforeDial checks that only confirmed slots serve traffic.
It assumes delivery of compensating releases and excludes executor restart.
It does not guarantee that a timer runs or recover slots after a confirmed router crashes.
See TestLostAddressResponse and TestAddressConfirmation.

- The lost variant leaves a pending slot charged after its timer fires.
- The timer variant lets a queued callback release a confirmed slot.
- The late variant allows a dial after expiry.

## Pool admission IDs

A router that supports IDs alone sends X-Fission-Admission with value 1 on a pool address request.
A supporting executor returns a fresh ID in that response header.
The router includes the ID in the UnTap body.
The executor removes the ID and decrements the request count under the same lock.
A short write consumes the ID locally.
A replacement pod starts with an empty set of IDs.
Without negotiation, legacy releases can consume only unidentified slots.

The poolrelease model explores two identified admissions and one address replacement.
NoForeignRelease protects the count of identified owners.
Tracked compares the executor ID set with the remaining owners.
The model permits lost releases and does not prove eventual delivery.
It excludes protection between two legacy requests.
See TestDelayedUnTap, TestAddressDelivery and TestAdmissionRoundTrip.

- The retry variant retains consumed IDs and accepts a duplicate release.
- The reuse variant accepts an unknown ID after pod replacement or replay.
- The legacy variant lets an unidentified release consume an identified slot.

## Matched trigger prefixes

`routerprefix` starts after route selection.
It checks exact, subtree and slash-terminated registrations for literal, templated and encoded prefixes.
`CorrectSuffix` requires the full path when `KeepPrefix` is set.
Otherwise it requires the path after removing the concrete prefix and normalizing the leading slash.
The model treats captures as decoded fragments.
See `TestMatchedTriggerPrefix` for matching, request headers and serialization over HTTP.

- The literal variant subtracts the declared pattern from the request.
- The separator variant also removes the slash added for subtree registration.
  A double slash exposes the resulting loss.

## Escaped paths on retry

`routerescape` checks two attempts for every prefix of one to four decoded bytes.
Each byte occupies one literal byte or three bytes in a percent escape.
`ExactBoundary` checks the offset where the encoded suffix starts.
`PreserveEscapes` checks that both attempts reach the same offset in the original path.
The model assumes valid escapes and leaves slash normalization and URL serialization to the Go tests.
See `TestRewriteEscapedSuffix`, `FuzzBackendSuffix` and `TestRetryPreservesFunctionPath`.

- The width variant counts every byte as a literal and violates `ExactBoundary`.
- The retry variant starts at the prior suffix and violates `PreserveEscapes`.

## Router retry accounting

`servicerefusal` follows a cached Service dial through the next resolution.
A refusal on a scale-to-zero Service must force a fresh lookup unless another request has already refreshed the address.
The same DNS name can identify both cache publications.
The model isolates the extra eviction on refusal.
It excludes the separate endpoint quarantine and timeout retry policies.
Run `go test -race -run "TestRoundTripRefusedIdleService|TestServiceRefusal" ./pkg/router` to check the cache behavior.

- `servicerefusal-keep.cfg` retains a refused address and violates `NoStaleRetry`.
- `servicerefusal-race.cfg` drops a fresh publication and violates `KeepRefresh`.
- `servicerefusal-scope.cfg` extends the eviction to other failures and violates `Scope`.

`routerretry` models two address lookups for a classic or streaming request.
Each lookup can take a router slot or request an executor slot for a refreshed Function.
A failed dial can abandon the first address before the retry delay.
`StablePath` checks that a second address lookup preserves the first backend path.
The model covers a direct internal route and single and repeated trigger prefixes.
`HeldThroughBody` requires one slot until the proxy finishes the response or the upgraded connection closes.
`ExactOwner` checks the release mode, lookup and Function generation.
`NoLeak` compares issued releases and held slots with admissions.
`NoLateLookup` checks that cancellation during backoff prevents another lookup.
The model counts an asynchronous UnTap when the router issues it.
It excludes network delivery, executor failover and repeated dials of the same admission.
See `TestRetryPreservesFunctionPath`, `TestResolutionAccounting`, `TestCanceledResolutionBackoff`, `TestClassicResponseHoldsSlotUntilDrain` and `TestWebSocketShutdownDrain`.

- `routerretry-path.cfg` rewrites the previous backend path and violates `StablePath`.
- `routerretry-headers.cfg` returns a classic slot at headers and violates `HeldThroughBody`.
- `routerretry-stream.cfg` drops the first streaming RPC slot and violates `NoLeak`.
- `routerretry-stale.cfg` releases against the handler snapshot and violates `ExactOwner`.
- `routerretry-cancel.cfg` schedules a retry after cancellation and violates `NoLateLookup`.

## Pool slot ownership during address delivery

`addressdelivery` starts after cache admission or successful pod publication.
A local warmup always returns its slot.
An HTTP handler returns its slot on cancellation before the write or when the writer accepts fewer bytes than the address length.
Once the writer accepts the full address, only the router can return that slot.
The model permits another request on the original pod and a replacement at the same address.
`NoLeak` and `NoForeignRelease` compare the active count to the modeled owners.
The model ends at the local handoff.
It excludes failures after the server buffers a full response, remote UnTap delivery and address reuse during remote release.
See `TestAddressDelivery` and `TestAddressDeliveryContext`.

- `addressdelivery-failure.cfg` leaves a failed write charged and violates `NoLeak`.
- `addressdelivery-late.cfg` releases after transfer and violates `NoForeignRelease`.
- `addressdelivery-reuse.cfg` releases by address alone and violates `NoForeignRelease`.

## Executor startup and orphan cleanup

`adoptpass` models two independent executor types with adoption enabled.
Each has a live object and an orphan with the previous instance ID.
A failed list or update leaves both objects with that ID.
`KeepLive` checks that the sweep preserves the live object.
`NoLateCleanup` prevents a new sweep after cancellation.
`NoLateReady` checks that shutdown clears readiness even if cache sync finishes late.
`Independent` requires a successful type to reach cleanup under fair scheduling while leadership lasts.
The model treats cancellation and cleanup admission as atomic events.
It excludes API requests already in flight, individual delete failures and subsequent restarts.
See `TestIncompleteAdoption`, `TestPoolAdoptionCompleteness` and `TestExecutorStartupCancellation`.

- `adoptpass-partial.cfg` sweeps after incomplete adoption and violates `KeepLive`.
- `adoptpass-cancel.cfg` starts cleanup after cancellation and violates `NoLateCleanup`.
- `adoptpass-sync.cfg` leaves readiness set after shutdown and violates `NoLateReady`.

## Service address families

`routefamily` models a synced leader with one or two pod addresses.
The Service starts with either IPv4 or IPv6 and can add the other family during a check.
The second slice may appear before or after that change.
`NoExtra` checks that an unused family cannot block a single-stack probe.
`Addressed` checks that a ready report covers every family in the last observed Service.
`Converged` allows an in-flight report to use an old snapshot.
With fair polling it requires the probe to match the final Service, pod addresses and available slices.
The model assumes successful API reads and excludes leadership changes.
See `TestExecutorServiceFamilies` and `TestExecutorMissingPodFamily`.

- `routefamily-pod.cfg` requires both pod addresses for a single-stack Service and violates `NoExtra`.
- `routefamily-address.cfg` accepts a missing pod address and violates `Addressed`.

## Executor route checks

`routecheck` starts with a ready replica and one blocked EndpointSlice request.
It considers both choices of stalled family.
`NoStale` requires readiness to clear when the round expires.
`Isolated` requires the healthy family to finish its check by then.
`RetryScheduled` requires another round to remain possible.
With fair scheduling and eventual API recovery, `Restored` checks that a fresh round restores readiness.
The model assumes the healthy request finishes within one interval and the transport respects cancellation.
It abstracts each deadline as an event and excludes leadership changes.
See `TestExecutorRouteTimeout` for the timed Go test.

- `routecheck-deadline.cfg` keeps the old probe result and violates `NoStale`.
- `routecheck-parallel.cfg` serializes checks behind the stalled call and violates `Isolated`.
- `routecheck-retry.cfg` stops checking after timeout and violates `RetryScheduled`.

## Executor Service handoff

`executorha` models two healthy replicas and one Lease transfer with a gap between leaders.
`RolloutReady` checks that both replicas can pass their Deployment probe once the leader publishes a route.
`NoStandby` and `AfterSync` restrict publication to a synced leader.
`RouteRepaired` checks that the next successful leader reconciliation repairs drift in the endpoint readiness or Service port.
The model combines both faults into one Boolean and does not bound the time to reconciliation.
`PreserveLeader` checks two races when the outgoing process withdraws its endpoint.
If it reads after the successor publishes, the pod UID prevents removal.
If the successor publishes between read and write, the EndpointSlice resource version prevents removal.

The model covers one address family and abstracts the Kubernetes update as a conditional write.
It assumes accurate leadership observations and excludes network partitions, probe delays and client retries.
An empty Lease or a pending route can interrupt requests.
See `TestExecutorRouteHandoff`, `TestStandbyRejectsExecutorRPCs` and `TestExecutorLeaderElection`.

## Provisioner leadership handoff

`warmhandoff` models one outgoing executor, a timer and a warmup worker.
The timer can fire before shutdown and reach its callback after shutdown.
`NoLateEntry` prevents that callback from starting work.
A callback already reading a Function must verify its schedule again under the function lock.
`NoRevival` checks that a retired schedule cannot start another worker.

`NoLateWrite` checks that a cancelled worker discards its result.
`Drained` requires admitted callbacks and workers to finish before the old provisioner returns.
The successor represents a process starting after a graceful shutdown.
The model assumes cooperative cancellation and excludes lease expiry during a network partition and writes already submitted to Kubernetes.
`TestProvisionerLeaderHandoff` runs two provisioners against shared fake clients.
`TestProvisionerJoinsFiredCallback` delays an API response across cancellation.

## Outstanding demand during warm-up

`warmdemand` models one function with targets from one to three pods and two worker slots.
A reconcile reserves one slot of demand for each running worker.
A target reduction allows existing workers to finish.
`NoExcess` forbids new admissions beyond observed demand.
`FillSlots` checks that each pass uses available slots while demand remains.
`Bounded` checks the worker cap.
Negative controls ignore workers, count them twice or remove the cap.
`TestProvisionerOutstandingWarmups` checks repeated passes, reduced targets and failed workers.
The model assumes accurate ready counts and serialized admission.
It excludes informer lag, multiple provisioners and elapsed time.

## Provisioner workers during a schedule change

`warmup` follows a single worker slot across two enabled intervals.
A job admitted in the first interval can still be running when the second interval starts.
It keeps its slot until completion, but disabling provisioning revokes its permission to label a pod.
The worker and cleanup serialize their writes under the same function lock.
The cleanup action reads the live label because the informer can lag a successful write.

`Bounded` limits running jobs, and `CurrentLabel` rejects a label from a previous interval.
`KeepReplacement` checks that a late write cannot label a replacement pod.
`CurrentStatus` checks status retries against changes in function UID or generation.
The model assumes successful API operations and a single provisioner.
It does not model clock skew, multiple replicas or the interval between separate Kubernetes resource writes.
`TestProvisionerWarmupLifecycle` and `TestProvisionerStaleStatus` cover the worker and status paths.
`TestProvisionerCleanupRetry` also injects a failed pod patch and repeats reconciliation.

## CPU admission during a metrics outage

`cpuadmission` models one pod with one request slot over six collection intervals.
Without a CPU limit, a positive measurement must leave the slot available.
With a limit, a high reading prevents admission for three polling intervals (90 seconds).
A repeated timestamp cannot extend that period.
After expiry the executor applies the same request limit as it does before the first measurement.
A new high reading starts another exclusion period.
The model assumes comparable clocks and covers busy readings, repeated samples and missed polls.
`TestCPUAdmissionRecovery` checks the expiry boundary with a synthetic clock.

## CPU measurements for pool pods

`cpuscope` checks two pods with the same name in different namespaces.
One replaces an older pod whose cleanup can arrive after the new pod enters the cache.
A sample from another environment must have no effect.
The accepted CPU sample must be the newest delivered measurement for that pod since it entered the cache.
The model assumes comparable timestamps and one CPU value per timestamp.
Callers without timestamps retain the original arrival order and cannot detect stale samples.
See `TestCPUAdmissionSameNameAcrossNamespaces`, `TestCPUAfterPodNameReuse` and `TestAdoptedPodCPUAdmission`.

## Specialized pod cleanup

The `podcleanup` model follows a queued deletion when another pod can reuse the same namespace and name.
The informer and service index can observe the replacement at different times.
The queue must retain the original UID.
Both cache removal and Kubernetes deletion must check this UID.
The worker must remove the old route even if the informer already reports a replacement or no pod.
Only an active matching pod needs a Kubernetes delete request.
The model treats terminal pods as gone and assumes the cache can look up the queued UID directly.
The model permits one transient failure and checks the result when the worker finishes.
It excludes permanent outages, lost queue entries on restart and delays in finalization.
See `TestPoolPodControllerPodCleanup` and `TestCleanupRetiresQueuedService` for the corresponding worker tests.

## Pool Environment snapshots

`poolenv` checks that a specialization uses one Environment revision from pod selection through cache publication.
An update can publish a new revision for the next request.
Building a pod template must leave the shared Environment annotations intact.
The model covers one update and one specialization.
It assumes callers do not mutate a published Environment.

## Pool Deployment changes

The `poolselector` model checks one Environment with a plain pool and two possible image hashes.
It checks that label edits preserve the selector and that the pod template still matches it.
New plain pools exclude image pods even when the Environment has a reserved hash label.
Legacy Deployments keep their original selectors until recreation.
This pins any user labels in those selectors on warm pods and leaves legacy plain selectors broad.
The model excludes controller timing and assumes valid initial pool identity.
See `TestPoolSelector`, `TestLegacyPoolSelector`, and the Kubernetes test `TestEnvPoolsizeUpdate`.

`pooldeployment` checks one writer and one competing change to a Deployment.
A status change may have advanced the resource version since pool creation.
The pool manager reads the current Deployment, checks its identity and sends its resource version with the update.
A failed write leaves the previous environment active.
Deletion checks the UID because a replacement can reuse the name.
The model assumes atomic Kubernetes requests.
The fake-client tests also check finalizers and the environment and image labels on startup adoption.
Run `go test -race -run TestPoolDeployment ./pkg/executor/executortype/poolmgr`.

## Specialization reservations

Each pool cache miss and each successful capacity reservation owns a pending slot.
A provisioner call and a direct OnceOnly request bypass this step.
The model compares the counter to a set of owners for two calls on one executor.
L1 requires a rejected request to return its reservation.
L2 prevents a caller without a reservation from decrementing another request’s count.
The model groups publication and failed dispatch into one settlement step.
It excludes leader election itself and work already dispatched when leadership changes.
Run `go test -race -run 'TestL[12]' ./pkg/executor ./pkg/executor/fscache` to check the HTTP and publication paths.

## Deployment cache hits

`deployhit` checks a cached address with Service and Deployment references.
A hit needs both original objects, an address and an available deployment.
Each object must still have its recorded UID and be free of a deletion timestamp when read.
The model checks the two observations separately.
A later change can still invalidate the address.

## Concurrent creation

`createrace` models one worker that finds an object, creates it, or loses a race to create it.
After an `AlreadyExists` response, the worker reads the object again.
If the read fails or the object is terminating, the worker must retry without deleting the object by name.
The same protection applies if a Service adoption update fails after a create conflict.
Only a worker that created a Deployment can request cleanup after a readiness timeout.
An autoscaler must have the requested replica limits and target before the worker returns it.
The model abstracts the other worker into the outcome of the Kubernetes API calls.

## Rollback after failed specialization

`createrollback` starts when a failure requires cleanup.
The worker can own a Service, a Deployment, both or neither.
The autoscaler is the final operation, so a failed step never gives the worker an autoscaler to remove.
The model allows one replacement before deletion and an expired request context.
It assumes the API processes each delete with its UID precondition within the cleanup deadline.
It excludes changes to an object that retains its UID and explicit function deletion.

## Function and version deletion

`objectteardown` examines a single object at a name shared with a matching object of another kind.
The worker must check the identity labels for each kind, including when a list fails and the worker reads a known name.
The model assumes that the controller sets the identity labels and that a Function supplies its own version label.
The worker can encounter one concurrent replacement, ownership change or deletion.
The model checks the UID and resource version independently to expose a missing precondition.
It assumes that the initial function or version selector is current.
It does not model a second publication of the same version name before selection.

## Deployment scale-up

`deploymentwait` models the wait for available replicas.
One deadline covers every deployment read and the delay between reads.
The caller can expire before, with or after the wait deadline.
A blocked read must have a cancellation path when the deadline expires.
A reply received before the deadline can still be processed too late.
The model assumes a transport that honors request cancellation.
It checks that interruption is enabled and does not bound scheduler latency.
Run `go test -race -run TestWaitForDeployment ./pkg/executor/util` to exercise the client and timer paths.

`scalestart` models a cold start that requests a minimum replica count and a function update that preserves the count.
One concurrent status write, scale change, deletion or replacement can race the operation.
A scale retry reads the same deployment again and stops when the count already meets the minimum.
A lost or terminating deployment must leave the create path without triggering cleanup by name.
The model treats a successful readiness observation as immediate and checks its identity.
It does not model controller latency or repeated conflicts.

## Deployment scale-down

`deploymentcache` models two generations that share one Service address.
D1 checks that removal preserves the remaining owners.
The implementation counts those owners and shares one access time across them.
D2 rejects an idle snapshot after another insertion reuses its function key.
D3 requires an address tap or a request on either generation to invalidate an older idle scan.
The model treats publication and a request as separate actions and excludes Kubernetes API calls.
Run `go test -race -run 'TestD[123]' ./pkg/executor/fscache` for the cache checks.

S1 checks the latest local access time before the executor sends a scale request.
S2 checks that the deployment UID matches the scanned reference.
S3 uses the deployment resource version from the GET to reject a conflicting update.
The model assumes Kubernetes enforces this version and checks one replacement and one concurrent writer.
`scalelookup` continues where `idlescale` ends.
Two generations share a Service and a replacement can arrive during the scale write.
A local executor lookup waits until the write finishes.
A successful write forces a cache miss for the old entries even if the informer still reports a ready replica.
A conflict preserves the entries for normal validation.
The write must leave a later insertion available.
A lost reply can hide either a committed write or a failed attempt.
Both cases force a miss because the executor cannot distinguish them.
The model excludes requests already routed and other executor replicas.
Run `go test -race -run TestScaleZeroSharedAddress ./pkg/executor/fscache` to check shared addresses and cancellation.

Run `go test -race -run TestScaleDownStrategy_Reap ./pkg/executor/reaper/idle` for the fake-client checks.

## Idle pool eviction

The reaper lists idle pods and then checks each candidate before eviction.
The model follows one address and two pod identities within one function generation.
R1 protects requests counted by the executor even when they outlive the idle threshold.
R2 prevents an old scan from evicting a replacement.
R3 requires a fresh age check under the same lock as deletion.
The model abstracts router taps as timestamp updates.
It excludes traffic that the executor has yet to observe, retention policy and Kubernetes cleanup.
Run `go test -race -run TestPoolReap ./pkg/executor/fscache` to exercise these checks.

## Pool waiters

Only a pending specialization can deliver a pod to a queued caller.
W1 checks that a nonempty queue has a provider.
W2 bounds the sum of pending and published pods.
Each of two pods can serve two requests.
The model treats awakened callers as new arrivals and excludes cancellation during delivery, which `poolhandoff` checks separately.
Run `go test -race -run TestW1HasProvider ./pkg/executor/fscache` for the Go checks.

## Pool handoff

Two pending specializations each reserve one of two slots on their pod.
Two callers wait for the remaining slots.
The model follows the first setter while it holds the cache lock.
P1 bounds pod occupancy.
P2 checks that a canceled receiver cannot block the sender.
P3 checks that the setter uses available capacity if a live waiter remains.
The model assumes live callers can receive and omits specialization failure and queue insertion.
Run `go test -race -run 'TestP[123]' ./pkg/executor/fscache` to check these cases in Go.

## Workflow replay and cleanup

`workflowlate` models two writers that share a key and a finalizer that trims the log before listing keys.
It checks that successful cleanup and completed writes leave no key when storage calls succeed.
A failed read must preserve a live key even if the writer cannot verify the log.
The model excludes worker crashes and assumes each storage operation is atomic.
`workflowretention` uses two replicas, two runs with the same finish time and a retention count of one.
It checks that both replicas select the same survivor and that delayed cleanup preserves data for a replacement run.
The model assumes the replacement writes UID-prefixed keys and all cleanup workers understand those keys.
It does not cover mixed releases or failed storage requests.
`workflowregion` checks deterministic selection when more than one branch fails at entry.
It also checks that timers in two regions can use the same branch and state names.
`workflowspill` models two workers that write different large outputs before they compete to append a result.
It assumes different documents have different SHA-256 digests.
A losing write can consume storage until run cleanup.

`workflowwait` starts on a second visit to a Wait while the first delivery is still leased.
It checks that the new visit gets one independent timer even after sibling progress or checkpoint recovery.
Redelivery of the first message must leave the second wait intact.
The model covers queue identity and event order and omits wall-clock delays.
`workflowtimer` checks one timer armed at a known sequence and delivered at most twice.
It models a conflicting append and the subsequent history check as one step.
The Go tests also cover cleanup between pages of history.
Older queued messages have no sequence and can only check for termination across the full history.
`workflowpublish` checks a successful run that reaches completion before the first status update.
It covers small results, large results, replay of a legacy inline result and a status conflict.
Stored output is immutable during the check.
Deletion and payload encoding are outside this model.
`workflowdeadline` checks a quiet run with a three-tick deadline and a longer wait.
An early wake can trigger another check and a status write can take one tick.
The model checks requested wake times and assumes the queue serves them promptly.
It excludes clock skew and storage outages.
`workflowdispatch` starts with an empty tail after a scheduled task.
A second controller can cancel the run and trim some or all of the log.
A legacy timer can survive a partial trim that hides the cancellation.
The model checks the head at dispatch authorization, contiguous replay and guarded append retries.
It permits cancellation after authorization and does not model HTTP delivery.
`workflowstart` checks two controllers that observed an empty stream.
It treats deletion as one step and flags the first retry without progress.
Cleanup retains a head marker even if deletion wins before the first event.

`workflowadvance` checks transitions within a single event.
A Choice can loop before the controller checks the run timeout.
A branch that fails at entry can also take a Catch route without writing an event.
The engine fails the run with `Fission.PermanentError` if the same state and input repeat in that sequence.
A Catch route can change the document and make a second visit valid.
The model represents two possible documents and assumes that identical inputs lead to identical decisions.

`workflowdelivery` models two requests to one function that records an effect once per key.
It checks that different attempts have different keys and that a replay after log progress keeps its key.
It assumes atomic recording by the function.
The Go tests check the HTTP header and the Node.js integration tests check delivery through the router.

`workflowresponse` interrupts one request before or after the function sends its headers.
The model assumes a store can accept an append after context cancellation.
The controller must leave the attempt open on shutdown, route a timeout to its handler and classify a disconnect as a function error.

`workflowbackoff` checks a task with a two-attempt retry policy.
A transient error on the first attempt requires a timer.
A Catch route that returns to the task after recovery must schedule the next visit immediately.
The attempt number continues to increase across visits.

Run the corresponding Go tests with the race detector.

```sh
go test -race -run 'Test(W9|W1[0156789]|W20|W25|DecideRetryFlow|WorkflowResponseInterruption|LateWorkflowTimer|LegacyTimerAfterJoin|Cleanup)' ./pkg/workflow
```

## Router endpoint cache

`endpointadmission` separates snapshot selection from the atomic counter increment.
Three readers compete for one slot on one pod in one router replica.
A1 limits active requests and A2 checks the balance of each counter.
A reference held by a snapshot or release must survive deletion of the last slice.
The model treats unused counters as zero and omits garbage collection, executor fallback and cross-replica traffic.

`endpointreplay` permits the store to finish its initial list before either of two Add callbacks completes.
I1 requires delivery of both before readiness.
I2 checks ownership after each completed callback, including updates that remove the function labels.
The model assumes serial delivery and omits reads during an update.

`slicehandoff` checks two namespace handlers that share one function key.
H1 requires a published slice to remain reachable when the previous slice leaves.
The model separates the empty-entry check from the final deletion under the shard lock.
The Go test also covers namespace removal.

Run the corresponding Go regressions with `go test -race -run 'Test(A1|A2|I1|I2|H1)' ./pkg/router/endpointcache`.

## RFC-0024 async dispatcher

The dispatcher's settle matrix maps onto `queue.tla` directly: a 2xx delivery is `Ack` and a 5xx, timeout or transport error is `Nack` (which the model dead-letters once the attempt budget is spent).
Its invariants A2/A3/A4 are the model's I1/I2/I3 — settled-exactly-once, current-lease-decides (the epoch guard), and honest dead-letter — so the dispatcher inherits them rather than re-proving them.
Permanent 4xx responses and MaxAge expiry use `Kill`, which is outside this model.

## Running TLC

Requires Java 11+ and `tla2tools.jar` from the official release (https://github.com/tlaplus/tlaplus/releases).

```sh
java -jar tla2tools.jar -config endpointadmission.cfg endpointadmission.tla
java -jar tla2tools.jar -config endpointreplay.cfg endpointreplay.tla
java -jar tla2tools.jar -deadlock -config queue.cfg queue.tla
java -jar tla2tools.jar -deadlock -config workflowfold.cfg workflowfold.tla
java -jar tla2tools.jar -deadlock -config eventlogsub.cfg eventlogsub.tla
```

`hack/run-tlc.sh` (the CI `tlc` job) runs all of the above plus the negative models.
`-deadlock` disables deadlock reporting — the models intentionally quiesce (all messages settled / run terminal) rather than loop forever.

For offline checks, run `./hack/run-tlc.sh --jar /path/to/tla2tools.jar`.
The script checks the local copy against the same SHA-256 digest as the download.
For each `.tla` file it runs the `.cfg` file with the same base name.
For each model with negative controls, add a matching `.checks` file.
Each line names a configuration without its extension and the invariant that must fail.
For example, `endpointadmission.checks` contains `endpointadmission-reset:A1PodLimit`.
Keep the model name before the first hyphen.
The runner reads the control files before starting TLC and uses a separate state directory for each configuration.
The script fails if a configuration has no result in the new trace directory.
You can combine `--jar` with `--specular` and `--trace-dir`.

## Inspect counterexamples with Specular

Run `./hack/run-tlc.sh` from the repository root for the same checks as CI.
To see which actions break an invariant, add `--specular` with the path to a trusted [Specular checkout](https://github.com/specular-org/Specular).
This option runs the checkout's Python trace reader locally.
It does not start the agent pipeline.
Use Python 3.10 or later.
The following example pins the revision used for these checks.

```sh
work=$(mktemp -d)
git clone --quiet --no-checkout https://github.com/specular-org/Specular.git "$work/Specular"
git -C "$work/Specular" checkout --quiet --detach 49a48a6ad1a7c727588fb9e71548cb6d60dcc7b0
./hack/run-tlc.sh --specular "$work/Specular" --trace-dir "$work/traces"
```

The optional `--trace-dir` path must be new.
It keeps one TLC log per configuration, even when a check fails.
Omit it to remove the logs when the script exits.

For example, `poolclaim-double.cfg` disables the resource version check.
Two requests read the same warm pod.
Both claims succeed, which violates `C1SingleClaim`.
Inspect the change to `accepted` and run the corresponding regression test.

```sh
(
  cd "$work/Specular" || exit 1
  python3 -m tools.inv_checking_tool "$work/traces/poolclaim-double.cfg.out" --track accepted
)
go test -race -run '^TestPoolClaim$' ./pkg/executor/executortype/poolmgr
```

To investigate a new interleaving, model the competing operations and state which inputs are bounded.
Keep a configuration that removes just the proposed guard.
Check that TLC reports the intended invariant and reproduce the action sequence in Go.
Run both configurations and the regression test after changing the implementation.
A passing model covers only the behavior represented in its state space.

## The negative models

```sh
java -jar tla2tools.jar -deadlock -config queue-unguarded.cfg queue.tla
java -jar tla2tools.jar -deadlock -config eventlogsub-blindwrite.cfg eventlogsub.tla
java -jar tla2tools.jar -deadlock -config quota-nonatomic.cfg quota.tla
java -jar tla2tools.jar -deadlock -config aliasgc-norecheck.cfg aliasgc.tla
```

are **expected to fail** — each documents why a guard exists:

- `deploymentcache-single.cfg` overwrites a previous address owner and violates `D1AddressOwners`.
- `deploymentcache-clear.cfg` removes all owners when one generation leaves and violates `D1AddressOwners`.
- `deploymentcache-reuse.cfg` evicts a replacement with the same key and violates `D2KeepReplacement`.
- `deploymentcache-stale.cfg` trusts an old idle scan and violates `D3KeepTouched`.
- `deploymentcache-hit.cfg` refreshes only one generation on a cache hit and violates `D3KeepTouched`.
- `deployhit-checkaddress.cfg` returns a hit with no address and violates `Address`.
- `deployhit-requirepair.cfg` accepts an incomplete pair of object references and violates `Complete`.
- `deployhit-matchuid.cfg` accepts a replacement with the same name and violates `Identity`.
- `deployhit-checkdeletion.cfg` accepts an object pending deletion and violates `Active`.
- `createrace-trackcreator.cfg` allows the losing worker to remove a Deployment after a timeout and violates `OwnedCleanup`.
- `createrace-recheckwinner.cfg` skips the scale limits check after a create conflict and violates `Bounds`.
- `createrace-rejectdeleting.cfg` accepts a terminating object and violates `Live`.
- `createrace-protectmissing.cfg` permits cleanup after a failed read of the winning object and violates `OwnedCleanup`.
- `createrace-fixtarget.cfg` leaves the autoscaler pointed at the wrong Deployment and violates `Target`.
- `createrollback-record.cfg` schedules deletion of objects the worker did not create and violates `OwnsDeletes`.
- `createrollback-uid.cfg` deletes a replacement by name and violates `PreserveReplacement`.
- `createrollback-context.cfg` reuses an expired context and violates `FinishCleanup`.
- `objectteardown-kind.cfg` uses a Service match to select a different kind and violates `SelectedKind`.
- `objectteardown-fallback.cfg` trusts a cached name without checking labels and violates `SelectedKind`.
- `objectteardown-labels.cfg` lets custom metadata replace identity labels and violates `SelectedKind`.
- `objectteardown-uid.cfg` removes the UID check and violates `SameObject`.
- `objectteardown-version.cfg` ignores an ownership change on the same object and violates `SameOwner`.
- `deploymentwait-read.cfg` leaves a stalled read without cancellation and violates `ReadBounded`.
- `deploymentwait-reply.cfg` accepts a delayed response and violates `NoLateSuccess`.
- `deploymentwait-caller.cfg` hides a caller deadline and violates `CallerPreserved`.
- `scalestart-scaleversion.cfg` scales from a stale deployment read and violates `PreserveScale`.
- `scalestart-specversion.cfg` writes a stale replica count with a function update and violates `PreserveScale`.
- `scalestart-checkminimum.cfg` ignores a higher replica count after a conflict and violates `PreserveScale`.
- `scalestart-checkowner.cfg` retries against a replacement deployment and violates `Owned`.
- `scalestart-checkready.cfg` accepts a replacement during the availability wait and violates `ReadyOwner`.
- `scalestart-safeexit.cfg` allows cleanup by name after the deployment disappears and violates `NoCleanup`.
- `scalelookup-early.cfg` permits a lookup before the write finishes and violates `Wait`.
- `scalelookup-stale.cfg` ignores a successful scale write and violates `NoOldHit`.
- `scalelookup-lost.cfg` reuses the address after a lost reply and violates `NoOldHit` if the write committed.
- `scalelookup-late.cfg` includes a replacement in the completed write and violates `ReplacementSurvives`.
- `idlepass-eager.cfg` reads policy on an empty pass and violates `Demand`.
- `idlepass-partial.cfg` dispatches after a failed policy read and violates `Authorized`.
- `idlepass-foreign.cfg` dispatches another executor’s candidate and violates `Authorized`.
- `idlepass-first.cfg` skips a second candidate and violates `Complete`.
- `idlepass-retain.cfg` holds the snapshot after the pass and violates `Released`.
- `idlescale-touch.cfg` ignores a tap during the deployment read and violates `S1StillIdle`.
- `idlescale-replace.cfg` accepts an unrelated deployment under the same name and violates `S2SameDeployment`.
- `idlescale-blind.cfg` overwrites an intervening change and violates `S3NoLostUpdate`.
- `webhookcert-mint.cfg` rotates on every upgrade and violates `StableAdmission`.
- `webhookcert-expiry.cfg` ignores the renewal window and violates `ValidReuse`.
- `webhookcert-names.cfg` ignores changed DNS names and violates `CorrectHost`.
- `webhookcert-force.cfg` ignores an explicit rotation and violates `RotationHonored`.
- `webhookcert-split.cfg` generates an independent trust bundle and violates `EventualMatch`.
- `poollookup-send.cfg` ignores cancellation before acceptance and violates `CanLeave`.
- `poollookup-receive.cfg` ignores cancellation while awaiting a reply and violates `CanLeave`.
- `poollookup-buffer.cfg` blocks on a late reply and violates `CanReply`.
- `poollifecycle-zero.cfg` creates a disabled pool and violates `NoDisabledPool`.
- `poollifecycle-stale.cfg` keeps an old Environment cached and violates `CurrentCache`.
- `poollifecycle-early.cfg` skips an existing image pool and violates `OnlyCurrentImage`.
- `poollifecycle-late.cfg` admits an outdated request and violates `NoStaleRequest`.
- `fnfinal-full.cfg` replaces the typed object and violates `PreserveSpec`.
- `fnfinal-version.cfg` omits the version check and violates `KeepOther`.
- `fnfinal-owner.cfg` retries against a changed Function and violates `SkipStale`.
- `fnfinal-drop.cfg` abandons a metadata conflict and violates `Converge`.
- `funcdispatch-miss.cfg` accepts a cache miss as proof of deletion and violates `LivePreserved`.
- `funcdispatch-retry.cfg` forgets a failed cleanup target and violates `RetryPossible`.
- `funcdispatch-switch.cfg` skips the previous backend and violates `ReleasedClean`.
- `funcdispatch-uid.cfg` removes a replacement's finalizer and violates `ReplacementProtected`.
- `funcdispatch-drain.cfg` ignores a concurrent deletion and violates `DrainSafe`.
- `routeedit-path.cfg` clears an omitted path and violates `HasPath`.
- `routeedit-method.cfg` applies the GET default and violates `HasMethod`.
- `routeedit-fresh.cfg` restores an old path and violates `KeepMove`.
- `routeedit-uid.cfg` edits a replacement and violates `KeepReplacement`.
- `routeedit-check.cfg` skips the duplicate check after a move and violates `Unique`.
- `envedit-uid.cfg` writes to a replacement and violates `SameTarget`.
- `envedit-fresh.cfg` restores the original pool size and violates `KeepResize`.
- `envedit-limit.cfg` replaces an existing limit with the request and violates `KeepBound`.
- `envedit-validate.cfg` ignores a lower limit after a conflict and violates `Fits`.
- `envdispatch-error.cfg` treats an API error as deletion and violates `ConfirmedDelete`.
- `envdispatch-miss.cfg` overwrites the previous image during verification and violates `NoLostImage`.
- `envdispatch-replace.cfg` forgets to retire the previous UID and violates `NoOrphan`.
- `envdispatch-failure.cfg` saves an unsuccessful update and violates `LastSuccess`.
- `imageadoption-orphan.cfg` discards an idle Deployment after a failed delete and violates `ReclaimIdle`.
- `imageadoption-lost.cfg` omits registration after restart and violates `ReclaimIdle`.
- `imageadoption-attached.cfg` ignores the first request and violates `KeepAttached`.
- `imageadoption-blind.cfg` deletes after replacement or ownership change and violates `KeepForeign`.
- `imageadoption-drop.cfg` abandons cleanup after one failure and violates `ReclaimIdle`.
- `poolownership-queue.cfg` trusts a stale queue entry and violates `ClaimOwnPool`.
- `poolownership-env.cfg` ignores the Environment UID and violates `ReapUnused`.
- `poolownership-image.cfg` ignores the image hash and violates `ReapUnused`.
- `poolownership-error.cfg` treats a failed list as empty and violates `KeepUncertain`.
- `poolclaim-double.cfg` lets two readers claim one warm pod and violates `C1SingleClaim`.
- `poolclaim-stale.cfg` lets a stale patch claim a replacement pod and violates `C2SameIncarnation`.
- `poolprobe-delay.cfg` skips a successful first probe opportunity and violates `P2First`.
- `poolprobe-running.cfg` admits a running pod before the fetcher listens and violates `P1Gate`.
- `poolprobe-retry.cfg` suppresses the next probe after an early failure and violates `P3Retry`.
- `warmfeed-seed.cfg` misses a ready pod at startup and violates `Reachable`.
- `warmfeed-watch.cfg` drops the readiness transition and violates `Reachable`.
- `warmfeed-dirty.cfg` loses an event during rejection and violates `Reachable`.
- `warmfeed-stale.cfg` accepts a stale key after readiness regresses and violates `SafeClaim`.
- `readyqueue-blocking.cfg` waits for a pod after cancellation and violates `Q1Cancelable`.
- `readyqueue-cancel.cfg` loses the signal when its owner cancels and violates `Q2Reachable`.
- `readyqueue-batch.cfg` leaves the second queued key unreachable and violates `Q2Reachable`.
- `readyqueue-extra.cfg` signals every insertion while another consumer owns the signal and violates `Q3Exclusive`.
- `mqdirect-follow.cfg` visits a redirect destination and violates `Direct`.
- `mqdirect-accept.cfg` accepts a redirect and violates `Success`.
- `mqreply-prefix.cfg` and `mqreply-short.cfg` publish incomplete replies and violate `Whole`.
- `mqreply-unbounded.cfg` reads past the overflow byte and violates `Bounded`.
- `mqreply-mark.cfg` marks an offset without confirmation and violates `Confirmed`.
- `kafkastart-blind.cfg` trusts an unconfirmed commit and violates `NoSkip`.
- `kafkastart-one.cfg` verifies only one partition and violates `Ready`.
- `kafkastart-overwrite.cfg` replaces an existing position and violates `Preserve`.
- `kafkafirst-omit.cfg` omits the first offset and violates `Replay`.
- `kafkafirst-advance.cfg` marks past an unsettled record and violates `NoEarlyAck`.
- `kafkafirst-tail.cfg` uses the moving high-water mark and violates `Replay`.
- `kafkaretry-restart.cfg` cancels the healthy partition and violates `Independent`.
- `kafkaretry-reinvoke.cfg` repeats a completed invocation and violates `Reuse`.
- `kafkaretry-skip.cfg` advances without acknowledgment and violates `Ordered`.
- `kafkaack-ack.cfg` marks a failed output and violates `Prefix`.
- `kafkaack-skip.cfg` marks past an earlier failed output and violates `Prefix`.
- `kafkaack-cancel.cfg` ignores observed cancellation and violates `NoLateMark`.
- `kafkaack-closed.cfg` dereferences a closed channel result and violates `SafeClose`.
- `watchlife-late.cfg` leaks the result of a cancelled open and violates `Owned`.
- `watchlife-error.cfg` retains a failed stream during retry and violates `Owned`.
- `watchlife-prune.cfg` skips cancellation on withdrawal and violates `Scoped`.
- `watchlife-admit.cfg` admits a queued start after withdrawal and violates `Scoped`.
- `watchlife-exit.cfg` terminates the process on a reconnect failure and violates `Isolated`.
- `cronowner-prune.cfg` retains an inactive schedule and violates `LiveOnly`.
- `cronowner-late.cfg` lets an update restore a removed schedule and violates `LiveOnly`.
- `cronowner-cancel.cfg` permits stale delivery and violates `NoOldDelivery`.
- `cronowner-stop.cfg` retains a schedule after shutdown and violates `LiveOnly`.
- `publisher-park.cfg` leaves a worker waiting on an empty channel and violates `IdleExit`.
- `publisher-split.cfg` splits decrement and release, which violates `Serialized`.
- `publisher-lost.cfg` skips the wake while the last worker exits and violates `NoStranding`.
- `tenantreplay-drop.cfg` consumes the only notification on error and violates `NoLoss`.
- `tenantreplay-lookup.cfg` retries a removed tenant without checking the cache and violates `NoStale`.
- `tenantreplay-list.cfg` enqueues resources after removal during the list and violates `NoStale`.
- `watchreplace-run.cfg` misses a replacement WorkflowRun and violates `ObserveCreation`.
- `watchreplace-build.cfg` misses a replacement Package with unchanged content and violates `ObserveCreation`.
- `watchreplace-publish.cfg` misses a ready replacement and violates `ObserveCreation`.
- `watchreplace-version.cfg` skips a replacement FunctionVersion and violates `ObserveCreation`.
- `watchreplace-finalizer.cfg` ignores deletion without a generation change and violates `ObserveDeletion`.
- `watchreplace-tenant.cfg` admits updates outside the tenant set and violates `Scoped`.
- `watchreplace-all.cfg` admits routine status writes and violates `Quiet`.
- `purgeprogress-steal.cfg` replaces an outstanding mark and violates `NoMiss`.
- `purgemark-blind.cfg` deletes unconditionally and violates `KeepNewWrite`.
- `purgemark-version.cfg` trusts a reused version and violates `KeepNewWrite`.
- `purgemark-overwrite.cfg` keeps the mark on overwrite and violates `KeepNewWrite`.
- `purgemark-replace.cfg` copies the mark to a replacement and violates `KeepNewWrite`.
- `purgemark-any.cfg` accepts a later batch’s mark and violates `KeepNewWrite`.
- `stateindex-manager.cfg` publishes readiness when the manager starts and violates `ReadyHasClaim`.
- `stateindex-failed.cfg` publishes readiness after a failed list and violates `ReadyHasClaim`.
- `stateindex-early.cfg` allows a reconcile before initialization and violates `KeepNewerClaim`.
- `stateindex-parallel.cfg` allows a second snapshot to overwrite a newer claim and violates `KeepNewerClaim`.
- `statecleanup-missing.cfg` treats a missing mark as an empty page and violates `NoPrematureRelease`.
- `statecleanup-owner.cfg` ignores a replacement UID and violates `CurrentOwnerOnly`.
- `statecleanup-index.cfg` trusts an incomplete local index and violates `CurrentOwnerOnly`.
- `statecleanup-once.cfg` reuses the first page decision after ownership changes and violates `CurrentOwnerOnly`.
- `statecleanup-release.cfg` removes the replacement finalizer and violates `KeepReplacementFinalizer`.
- `tenantrefresh-order.cfg` publishes an older cache read last and violates `Converged`.
- `tenantrefresh-callback.cfg` trusts an old onboarding notification and violates `Converged`.
- `tenantrefresh-termination.cfg` counts a terminating tenant and violates `Converged`.
- `tenantrefresh-notify.cfg` misses the termination event and violates `Converged`.
- `routetenant-late.cfg` publishes an old resolution after cleanup and violates `TableScoped`.
- `routetenant-cache.cfg` restores a cached route during resync and violates `TableScoped`.
- `routetenant-sweep.cfg` skips cleanup and violates `TableScoped`.
- `routetenant-signal.cfg` omits the rebuild request and violates `MuxConverged`.
- `bundle-startup.cfg` waits after startup failure and violates `OnlyHealthyWaits`.
- `bundle-worker.cfg` ignores a failed worker and violates `OnlyHealthyWaits`.
- `bundle-job.cfg` waits for a signal after job completion and violates `OnlyHealthyWaits`.
- `bundle-cancel.cfg` joins a worker before cancellation and violates `CanDrain`.
- `bundle-status.cfg` reports success after worker failure and violates `ExitStatus`.
- `tooltenant-finalizer.cfg` restores membership on a late finalizer update and violates `Membership`.
- `tooltenant-sweep.cfg` omits cleanup and violates `Withdrawn`.
- `tooltenant-order.cfg` allows an in-flight publication after cleanup and violates `Withdrawn`.
- `tooltenant-check.cfg` processes a pending request without checking membership and violates `Withdrawn`.
- `pooldefault-routerdefault.cfg` bypasses a warm endpoint and violates `WarmLocal`.
- `pooldefault-executordefault.cfg` rejects a valid cold start and violates `Accepted`.
- `pooldefault-releasedefault.cfg` leaks an executor slot and violates `Balanced`.
- `pooldefault-watchdefault.cfg` skips configuration refresh and violates `Rotated`.
- `snapshotrefs-lookup.cfg` skips snapshot lookup and violates `Updated`.
- `snapshotrefs-verifyowner.cfg` accepts a previous owner and violates `Owner`.
- `snapshotrefs-filtergeneration.cfg` recycles unrelated generations and violates `Scoped`.
- `deployrefresh-useownerns.cfg` reads the workload namespace and violates `Updated`.
- `deployrefresh-usemain.cfg` adds a container for the environment name and violates `Topology`.
- `deployrefresh-keepimage.cfg` resets the selected image and violates `Runtime`.
- `deployrefresh-checkidentity.cfg` updates a replacement and violates `Scoped`.
- `deployrefresh-checkrevision.cfg` overwrites a concurrent change and violates `ConcurrentEdit`.
- `deploymarker-includedigest.cfg` misses a change with an equal sum and violates `RollOnChange`.
- `deploymarker-stableorder.cfg` changes the marker on replay and violates `NoFalseRoll`.
- `deploymarker-stamponcreate.cfg` omits the initial marker and violates `NoFalseRoll`.
- `deploymarker-stamponrefresh.cfg` drops the marker during refresh and violates `NoFalseRoll`.
- `configwatch-listenearly.cfg` misses an update before election and violates `NoLostChange`.
- `configwatch-drain.cfg` drops pending keys at election and violates `NoLostChange`.
- `configwatch-leaderonly.cfg` lets a standby refresh pods and violates `SingleWriter`.
- `configwatch-watchadds.cfg` drops a replacement after deletion and violates `NoLostChange`.
- `configwatch-ignoreinitial.cfg` queues the initial list and violates `NoStartupRoll`.
- `configadopt-capturebefore.cfg` records a later revision during publication and violates `Fresh`.
- `configadopt-comparerevision.cfg` adopts a stale pod and violates `Fresh`.
- `configadopt-selectsnapshot.cfg` checks the wrong generation and violates `KeepWarm`.
- `configadopt-rejectunknown.cfg` trusts a missing stamp and violates `Verified`.
- `refreshretry-retryfailure.cfg` drops failed work and violates `Fresh`.
- `refreshretry-remembersuccess.cfg` repeats a successful refresh and violates `Once`.
- `refreshretry-checkrevision.cfg` skips a newer revision and violates `Fresh`.
- `streamstart-splittimeout.cfg` applies the classic timeout to both streaming attempts and violates `StreamProgress`.
- `streamstart-honorparent.cfg` ignores stream cancellation and violates `ParentBound`.
- `streamstart-boundclassic.cfg` drops the classic deadline and violates `ClassicBound`.
- `poolrotate-matchenvironment.cfg` leaves a pinned pod on the old configuration and violates `Fresh`.
- `poolrotate-matchuid.cfg` recycles a different Function with the same name and violates `Isolated`.
- `poolrotate-checkpoduid.cfg` deletes a replacement pod and violates `Preserved`.
- `poolruntime-name.cfg` misses a renamed runtime without a PodSpec and violates `NoStaleLookup`.
- `poolruntime-cache.cfg` accepts a ready replacement before cleanup and violates `NoStaleLookup`.
- `poolruntime-list.cfg` tries to claim an already replaced runtime and violates `NoStaleClaim`.
- `poolruntime-patch.cfg` adopts a runtime replaced after listing and violates `NoStaleAdoption`.
- `poolreplay-blind.cfg` refreshes on every repeat observation and violates `ReplaySafe`.
- `asyncpin-miss.cfg` treats a route miss as deletion and violates `Pinned`.
- `asyncpin-error.cfg` falls back after a failed read and violates `Pinned`.
- `asyncpin-redirect.cfg` follows a redirect within one attempt and violates `SingleCall`.
- `asyncpin-marker.cfg` retries a function-generated 404 on v2 and violates `SingleCall`.
- `archivelist-skipmissingentry.cfg` aborts the listing on a concurrent delete and violates `KeepStable`.
- `archivelist-preserverooterror.cfg` treats a missing storage directory as empty and violates `SurfaceFailure`.
- `archivelist-reportfailure.cfg` returns an empty HTTP 200 on a storage error and violates `ValidResponse`.
- `archiveput-stage.cfg` exposes a partial archive and violates `Atomic`.
- `archiveput-hidestaging.cfg` exposes an internal filename and violates `Private`.
- `archiveput-checksize.cfg` publishes an incomplete upload and violates `Complete`.
- `archiveput-checkcancel.cfg` publishes a cancelled upload and violates `Complete`.
- `archiveput-checkdigest.cfg` publishes a file with a mismatched checksum and violates `Complete`.
- `archiveput-checkclose.cfg` ignores a close error and violates `Complete`.
- `archiveput-cleanfailure.cfg` leaks a temporary file after an error and violates `Clean`.
- `uploadretry-keepsource.cfg` moves the only source before acknowledgement and violates `Retryable`.
- `uploadretry-hashstream.cfg` hashes a later revision of the source and violates `Consistent`.
- `uploadretry-ownstaging.cfg` overwrites the sibling archive and violates `Isolated`.
- `uploadretry-checkid.cfg` accepts an empty response ID and violates `Identified`.
- `specfiles-honorfiles.cfg` keeps an excluded file and violates `Files`.
- `specfiles-honordirs.cfg` keeps a child of an excluded directory and violates `Trees`.
- `specfiles-requireinput.cfg` packs an empty selection and violates `Input`.
- `specfiles-cleanup.cfg` leaves a temporary archive after apply and violates `Clean`.
- `specpaths-checkparent.cfg` admits a sibling directory with the same prefix and violates `Boundary`.
- `specpaths-relative.cfg` saves an absolute path and violates `Portable`.
- `specpaths-reuse.cfg` creates a second declaration for the same pattern and violates `Unique`.
- `specpaths-literalroot.cfg` expands the project directory as a glob and violates `Correct`.
- `zippublish-literal.cfg` selects a similarly named file and violates `Exact`.
- `zippublish-stage.cfg` overwrites the existing ZIP before the write completes and violates `Preserved`.
- `zippublish-checkzip.cfg` ignores the final ZIP write error and violates `Finalized`.
- `zippublish-checkfile.cfg` ignores the file close error and violates `Closed`.
- `zippublish-checkcancel.cfg` publishes after observing cancellation and violates `Active`.
- `archivereuse-publish.cfg` publishes a direct bucket URL for an S3 upload and violates `Portable`.
- `archivereuse-route.cfg` reuses a legacy direct bucket URL and violates `Portable`.
- `archivereuse-checkscope.cfg` uses a private object for a shared upload and violates `Shared`.
- `archivereuse-checkorigin.cfg` accepts a URL outside the configured storage service and violates `Storage`.
- `archivereuse-checkdigest.cfg` reuses a different digest and violates `Matching`.
- `archivereuse-checkexists.cfg` selects an object that no longer exists and violates `Present`.
- `archivedownload-abortstream.cfg` accepts a truncated HTTP response and violates `Intact`.
- `archivedownload-checkclose.cfg` publishes after a failed file close and violates `Closed`.
- `archivedownload-noreplace.cfg` overwrites a competing writer and violates `Preserved`.
- `archivedownload-checkcancel.cfg` publishes after cancellation and violates `Cancelled`.
- `archiveprune-checkcancel.cfg` deletes after cancellation and violates `Stop`.
- `archiveprune-readafterscan.cfg` misses a reference added during the scan and violates `KeepReferenced`.
- `archiveprune-respectage.cfg` deletes a recent upload and violates `KeepRecent`.
- `archiveprune-serialdelete.cfg` sends to a closed queue and violates `NoPanic`.
- `prunescope-wideread.cfg` omits a late tenant and violates `CompleteRead`.
- `prunescope-requiresuccess.cfg` deletes after a failed list and violates `FailClosed`.
- `prunescope-checkowner.cfg` deletes outside the static namespace set and violates `KnownOwner`.
- `archiveref-readsource.cfg` ignores a source reference and violates `Preserve`.
- `archiveref-readdeployment.cfg` ignores a deployment reference and violates `Preserve`.
- `archiveref-readpath.cfg` misses direct S3 links and violates `Preserve`.
- `archiveref-matchbucket.cfg` keeps an orphan because another bucket has the same key and violates `RemoveOrphan`.
- `s3scan-delimit.cfg` includes a sibling prefix and violates `Directory`.
- `s3scan-validatekey.cfg` treats other objects as archives and violates `ArchiveOnly`.
- `s3scan-requirecomplete.cfg` uses a partial result after an error and violates `Complete`.
- `s3scan-cancelio.cfg` leaves a scan running after cancellation and violates `Stop`.
- `coldowner-recheck.cfg` accepts a stale load and violates `Generation`.
- `coldowner-matchuid.cfg` accepts a replacement Function and violates `Owner`.
- `coldowner-checkversion.cfg` accepts a retired version and violates `Snapshot`.
- `coldowner-permitpinned.cfg` rejects a retained snapshot and violates `Available`.
- `buildlog-sender.cfg` sends an oversized response and violates `SmallReply`.
- `buildlog-legacy.cfg` stores an oversized legacy reply and violates `FitsStatus`.
- `buildlog-head.cfg` loses the final diagnostic and violates `Diagnostic`.
- `wsevent-uid.cfg` accepts a previous pod's event and violates `CurrentPod`.
- `wsevent-order.cfg` accepts an older transition and violates `LatestState`.
- `wsevent-end.cfg` removes a busy pod on close and violates `NoBusyEviction`.
- `wsevent-scan.cfg` ignores a connection after the idle scan and violates `RecheckHold`.
- `specializeretry-reader.cfg` reuses a consumed body and violates `CompleteBody`.
- `specializeretry-late.cfg` retries after the startup budget and violates `InBudget`.
- `specializeretry-connected.cfg` repeats a connected POST and violates `SingleLoad`.
- `specializeretry-ambiguous.cfg` retries an uncertain response and violates `SingleLoad`.
- `specializeretry-redirect.cfg` forwards a second load and violates `SingleLoad`.
- `specializeretry-prepare.cfg` disables a safe preparation retry and violates `PreparationRetry`.
- `fetchrecovery-inherited.cfg` lets a duplicate descriptor retain the lock and violates `Reclaimed`.
- `fetchrecovery-active.cfg` ignores the lock and violates `Protected`.
- `fetchrecovery-foreign.cfg` accepts a missing marker and violates `Protected`.
- `fetchrecovery-swap.cfg` skips the marker identity check and violates `Protected`.
- `fetchrecovery-early.cfg` removes the marker before the payloads and violates `Reclaimed` after another restart.
- `fetchstage-shared.cfg` lets a late writer change the published file and violates `StableBytes`.
- `fetchstage-race.cfg` allows two destination checks before either rename and violates `FirstWins`.
- `fetchstage-blind.cfg` skips the destination check under the lock and violates `FirstWins`.
- `fetchstage-leak.cfg` returns with temporary files and violates `Released`.
- `buildfiles-length.cfg` retains the entire Package name and violates `Fits`.
- `buildfiles-query.cfg` accepts ambiguous cleanup requests and violates `Rejected`.
- `buildfiles-temp.cfg` leaves the fetcher's temporary file and violates `Clean`.
- `buildfiles-reuse.cfg` reuses the source name on a second attempt and violates `Preserved`.
- `buildpipe-serial.cfg` waits for stdout before reading stderr and violates `CanFinish`.
- `buildpipe-line.cfg` abandons a long line and violates `Joined`.
- `buildpipe-cancel.cfg` leaves the command running and violates `Stopped`.
- `buildpipe-wait.cfg` returns without waiting and violates `Joined`.
- `pkgcommand-owner.cfg` accepts a replacement UID and violates `CurrentTarget`.
- `pkgcommand-generation.cfg` overwrites a changed spec and violates `CurrentTarget`.
- `pkgcommand-failed.cfg` restarts a completed build and violates `CurrentTarget`.
- `pkgcommand-ref.cfg` overwrites a changed function reference and violates `CurrentTarget`.
- `pkgcommand-conflict.cfg` commits a stale read and violates `CurrentTarget`.
- `prebuilt-recover.cfg` keeps the old failure after a deployment switch and violates `Fetchable`.
- `prebuilt-respectinput.cfg` rebuilds an explicit deployment after an environment edit and violates `NoBuild`.
- `prebuilt-checkrevision.cfg` clears a later source build and violates `Current`.
- `prebuilt-setready.cfg` leaves the readiness condition false and violates `Ready`.
- `envroll-retry.cfg` acknowledges a failed function read or deployment write and violates `Converged`.
- `envroll-checkgeneration.cfg` skips a rollback to the last successful image and violates `Converged`.
- `envroll-skipcurrent.cfg` rewrites a deployment already on the target image and violates `NoRepeat`.
- `envroll-protectscale.cfg` overwrites a concurrent scale operation and violates `ScaleSafe`.
- `envroll-copydefaults.cfg` applies a function override to shared defaults and violates `Isolated`.
- `envscope-resolvebuild.cfg` looks up the environment with an empty namespace and violates `BuildScope`.
- `envscope-resolvedelete.cfg` allows deletion despite a local reference and violates `InUse`.
- `envscope-resolvewatch.cfg` skips a local function during an image update and violates `Coverage`.
- `envscope-checklive.cfg` updates a function that changed after the list and violates `Current`.
- `envscope-retrylist.cfg` treats a failed list as a successful update and violates `Coverage`.
- `pkgscope-defaultread.cfg` reads an omitted namespace literally and violates `Routed`.
- `pkgscope-defaultwatch.cfg` skips the watch for an implicit reference and violates `Watched`.
- `pkgscope-keepexplicit.cfg` redirects an explicit foreign reference and violates `Distinct`.
- `pkgscope-recheck.cfg` writes status after a function changes its reference and violates `Current`.
- `pkgrollback-intent.cfg` updates a Function without first recording the pending rollout and violates `Recoverable`.
- `pkgrollback-resume.cfg` skips interrupted work when the rollback restores the old hash and violates `Converged`.
- `pkgrollback-checkstart.cfg` starts a superseded rollout and violates `Current`.
- `pkgrollback-checkfinish.cfg` commits a superseded revision and violates `Current`.
- `pkgrollback-stabletarget.cfg` rolls a Function again after a status-only write and violates `Stable`.
- `readywrite-version.cfg` accepts a stale status write and violates `OnlyServed`.
- `readywrite-recheck.cfg` retries without checking ownership or package outcome and violates `OnlyServed`.
- `readywrite-drop.cfg` discards a metadata conflict and violates `Recovered`.
- `readywrite-key.cfg` groups different revisions and violates `Independent`.
- `packageinit-version.cfg` accepts a stale write and violates `OwnerSafe`.
- `packageinit-owner.cfg` ignores a takeover after retry and violates `OwnerSafe`.
- `packageinit-skip.cfg` skips the missing baseline after an external status write and violates `FirstEdit`.
- `packageinit-latest.cfg` seeds the edited deployment and violates `FirstEdit`.
- `buildresult-input.cfg` accepts a changed source and violates `CurrentBuild`.
- `buildresult-generation.cfg` accepts a changed deployment and violates `CurrentBuild`.
- `buildresult-attempt.cfg` accepts a result from a previous running attempt and violates `CurrentBuild`.
- `buildresult-owner.cfg` accepts a replacement or a new build request and violates `CurrentBuild`.
- `buildresult-conflict.cfg` commits a stale read and violates `CurrentBuild`.
- `buildresult-failed.cfg` drops a retry after failure and violates `ChangedInputRetried`.
- `aliasresult-record.cfg` loses the terminal decision and violates `Recovered`.
- `aliasresult-fence.cfg` reuses another rollout's decision and violates `Isolated`.
- `aliasresult-waitforstatus.cfg` reads pending after alias convergence and violates `Visible`.
- `canaryreset-double.cfg` queues a terminal spec event before the reset and violates `RespectTimer`.
- `canaryreset-wake.cfg` drops a terminal reset and violates `Scheduled`.
- `canaryreset-timer.cfg` enqueues progress writes and violates `RespectTimer`.
- `canaryreset-uid.cfg` resets a replacement and violates `KeepNewer`.
- `canaryreset-generation.cfg` resets a newer generation and violates `KeepNewer`.
- `canaryreset-status.cfg` overwrites a concurrent status change and violates `KeepNewer`.
- `canarystep-reuse.cfg` accepts a replacement UID and violates `CurrentDecision`.
- `canarystep-edit.cfg` accepts a new generation and violates `CurrentDecision`.
- `canarystep-policy.cfg` ignores a change in eligibility and violates `CurrentDecision`.
- `canarystep-blind.cfg` omits the revision check at commit and violates `CurrentDecision`.
- `addressowner-reuse.cfg` omits UID and violates `NoReuse`.
- `addressowner-evict.cfg` lets a late invalidation erase the replacement and violates `PreserveNew`.
- `addressowner-join.cfg` combines live and pinned lookups and violates `PinnedResult`.
- `addressowner-stale.cfg` refreshes after selecting the cache key and violates `PublishedUnderTarget`.
- `toolstatus-drop.cfg` drops a conflicted write and violates `Converged`.
- `toolstatus-stale.cfg` retries a stale exposure decision and violates `Converged`.
- `toolname-conflict.cfg` forgets a rejected contender and violates `Winner`.
- `toolname-eviction.cfg` forgets an evicted contender and violates `Winner`.
- `toolname-wake.cfg` omits the retry on release and violates `Winner`.
- `toolname-clear.cfg` retains the former owner's positive status and violates `Status`.
- `toolname-refresh.cfg` advertises a contender after withdrawal and violates `Live`.
- `triggerowner-detect.cfg` ignores a replacement with the same generation and violates `Current`.
- `triggerowner-retire.cfg` retains both routes and violates `Current`.
- `triggerowner-index.cfg` leaves a stale reverse index and violates `Indexed`.
- `triggerowner-verify.cfg` trusts a stale list and violates `Current`.
- `triggerowner-guard.cfg` commits a stale read across replacement and violates `Current`.
- `aliasrefresh-cascade.cfg` omits the internal alias update on a Function event and violates `StickyCurrent`.
- `aliasrefresh-sticky.cfg` ignores the live generation and violates `StickyCurrent`.
- `aliasrefresh-internal.cfg` ignores alias replacement on the internal listener and violates `SplitCurrent`.
- `aliasrefresh-public.cfg` ignores alias replacement on the public listener and violates `PublicCurrent`.
- `aliasdrift-name.cfg` ignores the named target until resolution reaches the cache and violates `NameMapped`.
- `aliasdrift-target.cfg` drops a digest resolution event and violates `Converged`.
- `aliasdrift-patch.cfg` accepts a stale status patch and violates `CurrentWrite`.
- `aliasowner-name.cfg` accepts a stale name pin and violates `Owned`.
- `aliasowner-digest.cfg` selects a higher sequence from the old Function and violates `Owned`.
- `aliasowner-watch.cfg` misses the owner change and violates `Owned`.
- `toolqueue-parallel.cfg` lets an older read overwrite the final target and violates `Current`.
- `toolqueue-sdk.cfg` publishes updates out of order and violates `Consistent`.
- `toolqueue-drop.cfg` discards an event during reconciliation and violates `Current`.
- `toolalias-owner.cfg` accepts another Function's version and violates `OwnedSnapshot`.
- `toolalias-tool.cfg` reads absent Tool settings and violates `SafeProjection`.
- `toolalias-uid.cfg` reuses a deleted Function's entry and violates `SameFunction`.
- `toolalias-alias.cfg` reuses another alias's entry and violates `SameAlias`.
- `toolalias-withdraw.cfg` leaves an incompatible tool visible and violates `HideInvalid`.
- `externalroute-replay.cfg` skips the initial list after API installation and violates `Clean`.
- `externalroute-miss.cfg` drops the delayed add and violates `Clean`.
- `externalroute-name.cfg` deletes by name alone and violates `Preserved`.
- `externalroute-unguarded.cfg` removes a replacement and violates `Preserved`.
- `routeowner-public.cfg` keeps the old trigger handler and violates `PublicCurrent`.
- `routeowner-internal.cfg` keeps the old internal handler and violates `InternalCurrent`.
- `routeowner-pin.cfg` projects an old snapshot onto the replacement and violates `DropPin`.
- `routeowner-suffix.cfg` leaves an old internal route and violates `DropSuffix`.
- `routeowner-fresh.cfg` removes a replacement's route and violates `KeepFresh`.
- `claimcleanup-uid.cfg` deletes a replacement and violates `KeepReplacement`.
- `claimcleanup-retry.cfg` loses the UID on a retry and violates `KeepReplacement`.
- `claimcleanup-transient.cfg` abandons a failed delete and violates `RetireClaim`.
- `claimcleanup-conflict.cfg` claims after a conflict and violates `NoAmbiguousClaim`.
- `podaddress-stamp.cfg` adopts a replacement and violates `StampObserved`.
- `podaddress-uid.cfg` trusts a reused address and violates `RouteObserved`.
- `podaddress-host.cfg` accepts a partial IP match and violates `ExactAddress`.
- `podaddress-port.cfg` accepts the wrong runtime port and violates `ExactAddress`.
- `podpublish-uid.cfg` writes to a new pod with the same name and violates `LeaveReplacement`.
- `podpublish-pending.cfg` skips the pending check and violates `StayDrained`.
- `podpublish-clear.cfg` leaves publication pending after drain and violates `StayDrained`.
- `podpublish-retry.cfg` omits the UID on retry and violates `LeaveReplacement`.
- `podshutdown-full.cfg` spends the whole grace period in preStop and violates `ShutdownRoom`.
- `podshutdown-runtime.cfg` ignores the pod override for the runtime and violates `RuntimeBudget`.
- `podshutdown-fetcher.cfg` ignores the pod override for the fetcher and violates `FetcherBudget`.
- `idledrain-patch.cfg` removes the routing label of a replacement and violates `PreserveRouting`.
- `idledrain-delete.cfg` deletes a replacement on the first attempt and violates `PreservePod`.
- `idledrain-retry.cfg` loses the UID on retry and violates `PreservePod`.
- `executorsweep-name.cfg` deletes by name and violates `PreserveChanges`.
- `executorsweep-uid.cfg` misses an in-place update and violates `PreserveChanges`.
- `executorsweep-abort.cfg` stops after one conflict and violates `FinishSweep`.
- `serviceadoption-blind.cfg` adopts an orphan and violates `RetireOrphan`.
- `serviceadoption-sweep.cfg` deletes after a failed lookup and violates `PreserveUnknown`.
- `serviceadoption-delete.cfg` deletes a newer revision and violates `ProtectNewer`.
- `serviceadoption-stamp.cfg` adopts a newer revision and violates `ProtectNewer`.
- `versionservice-skip.cfg` leaves a retired Service behind and violates `NoLeak`.
- `versionservice-late.cfg` lets an active writer finish after cleanup and violates `NoLeak`.
- `versionservice-reuse.cfg` ignores a recreated version and violates `KeepReplacement`.
- `versionservice-scope.cfg` removes an unrelated Service and violates `KeepOther`.
- `versionservice-debounce.cfg` retains a stale publication record and violates `AllowRepublish`.
- `servicepublish-debounce.cfg` suppresses the new generation and violates `NewGenerationScheduled`.
- `servicepublish-stale.cfg` trusts a late request after cleanup and violates `NoResurrection`.
- `servicepublish-overlap.cfg` lets cleanup finish during a write and violates `NoResurrection`.
- `servicepublish-failure.cfg` drops the newer claim on failure and violates `PreserveNewer`.
- `servicepublish-late.cfg` runs an obsolete job after a newer write and violates `MonotoneSelector`.
- `poolplacement-tenant.cfg` searches the default workload namespace for a tenant pod and violates `PodFound`.
- `poolplacement-reference.cfg` uses an omitted reference namespace and violates `ServicePlaced`.
- `poolplacement-owner.cfg` ignores a new Function UID before the read and violates `KeepReplacement`.
- `poolplacement-race.cfg` deletes a Service that changed after the read and violates `KeepReplacement`.
- `executorha-readiness.cfg` requires every replica to be leader and violates `RolloutReady`.
- `executorha-leader.cfg` permits a standby to publish and violates `NoStandby`.
- `executorha-sync.cfg` publishes before cache sync and violates `AfterSync`.
- `executorha-owner.cfg` removes another pod's endpoint and violates `PreserveLeader`.
- `executorha-drift.cfg` accepts an unusable endpoint with the expected identity and violates `RouteRepaired`.
- `executorha-version.cfg` applies a stale withdrawal and violates `PreserveLeader`.
- `warmhandoff-gate.cfg` admits a queued callback after shutdown and violates `NoLateEntry`.
- `warmhandoff-retired.cfg` accepts a retired schedule after a delayed read and violates `NoRevival`.
- `warmhandoff-cancel.cfg` publishes a late result and violates `NoLateWrite`.
- `warmhandoff-join.cfg` returns while work is active and violates `Drained`.
- `warmup-count.cfg` forgets an occupied slot during disable and violates `Bounded`.
- `warmup-epoch.cfg` permits an old worker to restore a label and violates `CurrentLabel`.
- `warmup-cache.cfg` misses a recent label during cleanup and violates `CurrentLabel`.
- `warmup-pod.cfg` labels a replacement pod and violates `KeepReplacement`.
- `warmup-status.cfg` reports readiness for another function revision and violates `CurrentStatus`.
- `cpuadmission-zero.cfg` treats a missing CPU limit as zero capacity and violates `Unlimited`.
- `cpuadmission-stale.cfg` holds a busy sample indefinitely and violates `Recovery`.
- `cpuadmission-repeat.cfg` renews a stale sample on duplicate delivery and violates `Recovery`.
- `cpuscope-name.cfg` routes samples by pod name alone and violates `LatestCPU`.
- `cpuscope-remove.cfg` lets old cleanup remove the new metrics binding and violates `LatestCPU`.
- `cpuscope-birth.cfg` accepts a measurement from before cache admission and violates `LatestCPU`.
- `cpuscope-order.cfg` accepts an older measurement after a newer one and violates `LatestCPU`.
- `cpuscope-env.cfg` accepts a sample from another environment and violates `LatestCPU`.
- `podcleanup-stale.cfg` skips eviction when the informer no longer sees the pod and violates `RetireRoute`.
- `podcleanup-queue.cfg` reads the target UID from the informer after reuse and violates `KeepTarget`.
- `podcleanup-cache.cfg` evicts a replacement service and violates `KeepService`.
- `podcleanup-delete.cfg` deletes by name and violates `KeepPod`.
- `podcleanup-drop.cfg` drops a transient failure and violates `FinishCleanup`.
- `poolselector-mutable.cfg` includes editable labels in a new selector and violates `Immutable`.
- `poolselector-overlap.cfg` lets a new plain pool select image pods and violates `Isolated`.
- `poolselector-legacy.cfg` replaces a legacy selector during an update and violates `Immutable`.
- `poolselector-hash.cfg` copies an Environment image hash into a plain pod and violates `Routing`.
- `pooldeployment-adopt.cfg` accepts a replacement before the write and violates `P1KeepReplacement`.
- `pooldeployment-delete.cfg` deletes by name alone and violates `P1KeepReplacement`.
- `pooldeployment-blind.cfg` overwrites a concurrent update and violates `P2NoLostWrite`.
- `pooldeployment-cached.cfg` reuses a stale resource version and violates `P3CurrentRead`.
- `pooldeployment-error.cfg` publishes an unsuccessful update and violates `P4PublishOnSuccess`.
- `poolenv-reload.cfg` reads a different environment after pod selection and violates `E1OneEnvironment`.
- `poolenv-alias.cfg` writes template annotations into the shared environment and violates `E2NoTemplateWrites`.
- `pooladopt-deployment.cfg` publishes into the deployment cache and violates `D1ClaimedPodsReachable`.
- `pooladopt-early.cfg` stamps an unresolved pod and violates `D1ClaimedPodsReachable`.
- `pooladopt-reset.cfg` clears a concurrent request and violates `D2NoFalseIdle`.
- `pooladopt-charge.cfg` counts adoption as a request and violates `D3NoPhantomRequest`.
- `poolreap-cleanup.cfg` lets a delayed cleanup remove the replacement pod and violates `R2SamePod`.
- `poolreap-busy.cfg` omits the active request check and violates `R1NoBusyEviction`.
- `poolreap-reuse.cfg` omits the identity check and violates `R2SamePod`.
- `poolreap-split.cfg` allows a timestamp refresh after validation and violates `R3IdleAtEviction`.
- `leaderreserve-leak.cfg` skips cleanup after leadership loss and violates `L1NoLeak`.
- `leaderreserve-foreign.cfg` decrements without ownership and violates `L2NoForeignRelease`.
- `poolwait-evict.cfg` drops the queue when the last pod leaves a deleted function and violates `W1HasProvider`.
- `poolwait-hot.cfg` counts CPU-limited pods as providers and violates `W1HasProvider`.
- `poolwait-stranded.cfg` leaves callers queued after a failure and violates `W1HasProvider`.
- `poolhandoff-extra.cfg` allows one extra send and violates `P1PodCapacity`.
- `poolhandoff-block.cfg` allows cancellation to strand a sender and violates `P2CancelableSend`.
- `slicehandoff-detached.cfg` unlocks the shard before locking the entry and violates `H1PublishedSliceReachable`.
- `endpointadmission-reset.cfg` gives a returning pod a new counter while a reader holds the old one, violating `A1PodLimit`.
- `endpointreplay-store.cfg` reports readiness before handler replay, violating `I1ReplayBeforeReady`.
- `endpointreplay-stale.cfg` keeps a slice under its previous key, violating `I2SliceOwner`.
- `workflowfold-cas.cfg` lets two reconcilers append the same schedule and violates `NoDupSched`.
- `workflowfold-overlap.cfg` schedules a retry without a prior failure and violates `RetryAfterFail`.
- `workflowfold-zero.cfg` reports an outcome for attempt zero and violates `ResultHasSched`.
- `workflowbranch-early.cfg` joins when only one branch succeeded and violates `JoinAfterAllBranches`.
- `workflowlate-skip.cfg` omits the post-write check and violates `W29Reclaimed`.
- `workflowlate-order.cfg` lists keys before trimming the log and violates `W29Reclaimed`.
- `workflowlate-error.cfg` treats a read error as an empty stream and violates `W30KeepLive`.
- `workflowretention-tie.cfg` lets replicas disagree on tied runs and violates `W27SameSurvivor`.
- `workflowretention-direct.cfg` deletes data from a stale listing and violates `W28PreserveReplacement`.
- `workflowretention-scope.cfg` deletes the entire name-based scope and violates `W28PreserveReplacement`.
- `workflowbackoff-always.cfg` delays a task after a caught permanent error and violates `W25NoBackoffAfterCatch`.
- `workflowbackoff-unbounded.cfg` delays a task after retry exhaustion and violates `W25NoBackoffAfterCatch`.
- `workflowbackoff-never.cfg` schedules a retry before its timer fires and violates `W26RetryWaits`.
- `workflowresponse-stop.cfg` records a failed attempt on shutdown and violates `W22ShutdownReplay`.
- `workflowresponse-deadline.cfg` bypasses the timeout handler and violates `W23CatchTimeout`.
- `workflowdelivery-legacy.cfg` omits state and region and violates `W20DistinctAttempts`.
- `workflowdelivery-region.cfg` omits the region instance and violates `W20DistinctAttempts`.
- `workflowdelivery-head.cfg` includes the current log position and violates `W21StableRedelivery`.
- `workflowadvance-choice.cfg` allows the same Choice to repeat and violates `W18NoRepeatedTransition`.
- `workflowadvance-catch.cfg` allows an entry failure to loop through Catch and violates `W18NoRepeatedTransition`.
- `workflowadvance-state.cfg` rejects a valid second visit with new input and violates `W19AllowChangedInput`.
- `workflowpublish-early.cfg` records a reference before writing the output and violates `W40ReadableEvent`.
- `workflowpublish-legacy.cfg` drops a large inline result from a legacy event and violates `W41AccessibleOutput`.
- `workflowpublish-split.cfg` saves the phase before the acceptance condition and violates `W42AtomicAcceptance`.
- `workflowpublish-start.cfg` omits the start time for immediate success and violates `W43Started`.
- `workflowdeadline-resync.cfg` always waits for resync and violates `W37BoundedWake`.
- `workflowdeadline-retry.cfg` ignores the deadline on a failed status write and violates `W37BoundedWake`.
- `workflowdeadline-strict.cfg` permits work at the exact deadline and violates `W38ExpireOnTime`.
- `workflowdeadline-zero.cfg` requests a zero delay after a slow status write and violates `W39NoLostWake`.
- `workflowdispatch-head.cfg` skips the head check and violates `W31FreshAuthorization`.
- `workflowdispatch-fold.cfg` accepts a gap during replay and violates `W32ContiguousReplay`.
- `workflowdispatch-retry.cfg` retries past a hidden cancellation and violates `W33NoRetryAcrossGap`.
- `workflowstart-stale.cfg` applies an old lookup failure to a started run and violates `W15OneDecision`.
- `workflowstart-open.cfg` leaves an empty stream open after deletion and violates `W16NoRestart`.
- `workflowstart-spin.cfg` retries a conflicting append without reading the missing events and violates `W17NoSpin`.
- `workflowwait-reuse.cfg` shares a key across visits and violates `W34IndependentWait`.
- `workflowwait-restore.cfg` trusts an old checkpoint without a wait sequence and violates `W34IndependentWait`.
- `workflowwait-head.cfg` includes unrelated sibling progress in the key and violates `W35StableWait`.
- `workflowwait-legacy.cfg` skips duplicate detection for old messages and violates `W36NoEarlyWake`.
- `workflowtimer-fresh.cfg` reads the head at delivery and violates `W12Closed` after cancellation.
- `workflowtimer-unfenced.cfg` trims an active stream without advancing its head and violates `W13Reclaimed`.
- `workflowtimer-duplicate.cfg` reuses the current head on redelivery and violates `W14OneDelivery`.
- `workflowspill-attempt.cfg` lets a duplicate overwrite the accepted output and violates `W11ReplayWinningBytes`.
- `workflowregion-unordered.cfg` lets replays select different failures at branch entry and violates `W9SameFailure`.
- `workflowregion-shared.cfg` lets a closed region suppress a new retry timer and violates `W10OwnTimer`.
- `queue-unguarded.cfg` allows a stale settle to decide the outcome during a newer delivery, violating `NoOrphanedCurrentDelivery`.

- `eventlogsub-blindwrite.cfg` checks the topic subscription with `CasGuard = FALSE` (cursor commits as blind last-writer-wins Sets) and TLC finds the leadership-overlap trace — a consumer holding an older cursor view commits its smaller progress over a newer commit and regresses the cursor (`CursorMonotonic` violated).
  This is the documented reason RFC-0027's cursor writes must be KV version-CAS (`SetOptions.IfVersion`), not blind `Set`s.
- `quota-nonatomic.cfg` checks the keyspace quota with `AtomicQuota = FALSE` (the budget check and the counter increment are separate steps) and TLC finds the check-then-act trace — two writers both observe `count < MaxKeys`, both pass the check, and both commit past the budget (`QuotaNeverExceeded` violated).
  This is the documented reason RFC-0023's `statesvc` must enforce `MaxKeys` / the namespace byte budget with an atomic counter operation (a KV CAS or a counted transaction), not a plain read-check-then-write.
- `aliasgc-norecheck.cfg` checks the alias/GC race with `RecheckGuard = FALSE` (retention GC deletes on the snapshot its sweep took) and TLC finds the interleaving where an alias-create commits between GC's scan and its delete, stranding the alias on a deleted version (`NoDanglingAlias` violated).
  This is the documented reason RFC-0025's retention GC must re-check alias references inside the delete step (or gate delete on an alias-held finalizer/ownerRef), not act on the start-of-sweep snapshot.

## Scope and honesty

- The specs check **safety** on small bounds (1–2 messages, 2 dispatchers/reconcilers, 2 steps, 2 attempts, short clocks); protocol bugs of this shape almost always show up at tiny sizes.
- Liveness (every message eventually settles, every run eventually terminates) is deliberately left to the deterministic-simulation and `testing/synctest` layers described in each RFC's "Invariants & verification" section — bounded-clock TLC liveness adds noise for little insight here.
- The models simplify: single queue, linear workflows (no parallel/map), no MaxAge expiry, integer backoff of one tick; `eventlogsub` collapses a poison event's retry loop into its terminal ErrorTopic handling, models one subscription (per-subscription cursors are independent; min-cursor across subscriptions only tightens the trim bound), and leaves the age/size retention backstop out of the green model (it is documented loss by design).
- Read-page shape is not modeled: `eventlogsub` delivers per event, so a consumer's `Read` batch size — and the byte-bounded page of the optional `statestore.BoundedEventLog` (`ReadBounded`, used by the `statesvc` eventlog read route) — is a batching detail.
  The contract that keeps this honest is functional, not concurrent, and lives in the driver conformance suite: every non-empty page carries at least one event, and consumers stop on an empty page, never on a short one, so paging by `Seq` always makes progress and skips nothing.
- Per-request byte limits (`MaxValueBytes` and its admission ceiling, the eventlog append payload budget, the read page budget) are per-write or per-request checks with no shared counter, so `quota.tla` does not model them; only the `MaxKeys` counter race is a concurrency claim.
  Extend the model first when implementing the features that break these simplifications (e.g. parallel branches in RFC-0022 phase 2).

## CI

Specular is optional and runs locally.
The `tlc` job checks all guarded configurations and requires each negative control to fail on its named invariant.
