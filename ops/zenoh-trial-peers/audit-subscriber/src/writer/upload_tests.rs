//! Exercise the real upload path with synthetic credentials and loopback S3.
//! Never include captured requests, responses or logs in assertion messages.
use super::{sink, upload_diagnostic, Batch, Metrics};
use aws_credential_types::Credentials;
use aws_sdk_s3::{
    config::{retry::RetryConfig, timeout::TimeoutConfig, BehaviorVersion, Region},
    error::{ConnectorError, SdkError},
    operation::put_object::PutObjectError,
    primitives::SdkBody,
    Client,
};
use aws_smithy_runtime_api::http::{Response, StatusCode as SmithyStatusCode};
use axum::{
    body::Bytes,
    http::{HeaderMap, StatusCode},
    routing::put,
    Router,
};
use std::{
    io::Write,
    sync::{Arc, Mutex},
    time::Duration,
};
use tokio::{net::TcpListener, sync::mpsc, time::timeout};

const ACCESS: &str = "fixture-access-canary";
const SECRET: &str = "fixture-secret-canary";
const TOKEN: &str = "fixture-session-canary";
const KEY: &str = "fixture-object-canary";
const PAYLOAD: &str = "fixture-body-canary\nsecond-record\n";
const MESSAGE: &str = "fixture-message-canary";
const SIGNED_QUERY: &str = "X-Amz-Signature=fixture-signature-canary";
const UNSAFE_CODE: &str = "AccessDenied&#10;fixture-forged-line";
const OPAQUE_CODE: &str = "FixturePrivateCodeCanary";

#[derive(Clone, Default)]
struct Capture(Arc<Mutex<Vec<u8>>>);

impl Write for Capture {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(bytes);
        Ok(bytes.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

#[derive(Clone, Copy)]
enum Reply {
    Service(StatusCode, &'static str),
    Malformed,
    Disconnect,
    Timeout,
    RetryThenSuccess,
    RetryExhausted,
}

async fn upload(reply: Reply, replay: bool) -> String {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let endpoint = format!("http://{}", listener.local_addr().unwrap());
    let recovered = matches!(reply, Reply::RetryThenSuccess);
    let attempts = if recovered || matches!(reply, Reply::RetryExhausted) {
        2
    } else {
        1
    };
    let mut config = aws_sdk_s3::Config::builder()
        .behavior_version(BehaviorVersion::latest())
        .region(Region::new("us-east-1"))
        .credentials_provider(Credentials::new(
            ACCESS,
            SECRET,
            Some(TOKEN.into()),
            None,
            "fixture",
        ))
        .endpoint_url(&endpoint)
        .force_path_style(true)
        .retry_config(RetryConfig::standard().with_max_attempts(attempts));
    if matches!(reply, Reply::Timeout) {
        config = config.timeout_config(
            TimeoutConfig::builder()
                .operation_attempt_timeout(Duration::from_millis(200))
                .build(),
        );
    }
    let client = Client::from_conf(config.build());

    // Retain the generated signatures for negative assertions only.
    let signatures = Arc::new(Mutex::new(Vec::<String>::new()));
    let observed = signatures.clone();
    let app = Router::new().fallback(put(move |headers: HeaderMap, body: Bytes| {
        let observed = observed.clone();
        async move {
            let auth = headers["authorization"].to_str().unwrap();
            assert!(auth.contains(ACCESS));
            assert!(headers["x-amz-security-token"] == TOKEN);
            assert!(body.as_ref() == PAYLOAD.as_bytes());
            let signature = auth.split_once("Signature=").unwrap().1;
            assert!(!signature.is_empty());
            let mut requests = observed.lock().unwrap();
            requests.push(signature.to_owned());
            let (status, code) = match reply {
                Reply::Service(status, code) => (status, code),
                Reply::Malformed => {
                    return (
                        StatusCode::BAD_REQUEST,
                        format!("not XML: {MESSAGE} {TOKEN}"),
                    )
                }
                Reply::RetryExhausted => (StatusCode::SERVICE_UNAVAILABLE, "SlowDown"),
                Reply::RetryThenSuccess if requests.len() == 1 => {
                    (StatusCode::SERVICE_UNAVAILABLE, "SlowDown")
                }
                Reply::RetryThenSuccess => return (StatusCode::OK, String::new()),
                Reply::Disconnect | Reply::Timeout => unreachable!(),
            };
            // A storage gateway may echo sensitive inputs in an error response.
            let xml = format!(
                "<Error><Code>{code}</Code><Message>{MESSAGE} {auth} {TOKEN} \
                 {SECRET} {SIGNED_QUERY} {KEY} {PAYLOAD}</Message>\
                 <RequestId>fixture-request-canary</RequestId></Error>"
            );
            (status, xml)
        }
    }));
    let server = async {
        if matches!(reply, Reply::Disconnect) {
            let (socket, _) = listener.accept().await.unwrap();
            drop(socket);
            std::future::pending::<()>().await;
        } else if matches!(reply, Reply::Timeout) {
            let (_socket, _) = listener.accept().await.unwrap();
            std::future::pending::<()>().await;
        } else {
            axum::serve(listener, app).await.unwrap();
        }
    };

    // Tokio's current-thread test runtime keeps this subscriber local to the test.
    let capture = Capture::default();
    let output = capture.clone();
    let subscriber = tracing_subscriber::fmt()
        .with_max_level(tracing::Level::INFO)
        .without_time()
        .with_ansi(false)
        .with_writer(move || output.clone())
        .finish();
    let _guard = tracing::subscriber::set_default(subscriber);
    let metrics = Metrics::new("fixture").unwrap();
    let (tx, rx) = mpsc::channel(1);
    tx.send(Batch {
        key: KEY.into(),
        bytes: PAYLOAD.as_bytes().to_vec(),
        count: 2,
    })
    .await
    .unwrap();
    drop(tx);
    let writer = sink(
        Some(client),
        Some("fixture-bucket".into()),
        None,
        metrics.clone(),
        rx,
        replay,
    );
    tokio::select! {
        result = timeout(Duration::from_secs(15), writer) => result.expect("upload timed out").unwrap(),
        () = server => panic!("fixture stopped before the writer"),
    }

    let audit_failure = u64::from(!recovered && !replay);
    let replay_failure = u64::from(!recovered && replay);
    assert_eq!(metrics.write_errors_total.get(), audit_failure);
    assert_eq!(metrics.drop_total.get(), 2 * audit_failure);
    assert_eq!(metrics.replay_write_errors_total.get(), replay_failure);
    assert_eq!(metrics.replay_drop_total.get(), 2 * replay_failure);
    assert_eq!(
        metrics.batches_uploaded_total.get(),
        u64::from(recovered && !replay)
    );
    assert_eq!(
        metrics.replay_batches_uploaded_total.get(),
        u64::from(recovered && replay)
    );

    let bytes = capture.0.lock().unwrap();
    let logs = std::str::from_utf8(&bytes).expect("invalid log encoding");
    let signatures = signatures.lock().unwrap();
    if !matches!(reply, Reply::Disconnect | Reply::Timeout) {
        assert_eq!(signatures.len(), attempts as usize);
    }
    if let Some(category) = leaked_field(logs, &signatures) {
        panic!("sensitive {category} appeared in logs");
    }
    let failures: Vec<_> = logs
        .lines()
        .filter(|line| line.contains("batch upload failed"))
        .collect();
    assert_eq!(failures.len(), usize::from(!recovered));
    if recovered {
        return String::new();
    }
    let line = failures[0];
    assert!(line.contains("events=2") && line.contains(&format!("replay={replay}")));
    line.to_owned()
}

// Return the category only. A failing test must not copy the log into CI output.
fn leaked_field(logs: &str, signatures: &[String]) -> Option<&'static str> {
    let lower = logs.to_ascii_lowercase();
    for (category, marker) in [
        ("access ID", ACCESS),
        ("secret", SECRET),
        ("session token", TOKEN),
        ("authorization", "AWS4-HMAC-SHA256"),
        ("signed query", "X-Amz-Signature"),
        ("query value", "fixture-signature-canary"),
        ("object key", KEY),
        ("payload", "fixture-body-canary"),
        ("response message", MESSAGE),
        ("response identifier", "fixture-request-canary"),
        ("injected line", "fixture-forged-line"),
        ("unrecognized code", OPAQUE_CODE),
    ] {
        if lower.contains(&marker.to_ascii_lowercase()) {
            return Some(category);
        }
    }
    signatures
        .iter()
        .any(|sig| lower.contains(&sig.to_ascii_lowercase()))
        .then_some("request signature")
}

#[test]
fn leak_detector_catches_sensitive_values_in_an_extra_log_line() {
    let signatures = ["synthetic-signature".to_owned()];
    for value in [ACCESS, SECRET, TOKEN, SIGNED_QUERY, PAYLOAD, &signatures[0]] {
        let contaminated = format!("batch upload failed\nextra detail: {value}");
        assert!(leaked_field(&contaminated, &signatures).is_some());
    }
    assert!(leaked_field("batch upload failed code=AccessDenied", &signatures).is_none());
}

#[tokio::test]
async fn approved_service_codes_are_distinguishable_even_when_statuses_match() {
    // Synthetic statuses exercise the SDK parser. Providers can use different statuses.
    for (code, status) in [
        ("AccessDenied", StatusCode::FORBIDDEN),
        ("InvalidAccessKeyId", StatusCode::FORBIDDEN),
        ("SignatureDoesNotMatch", StatusCode::FORBIDDEN),
        ("ExpiredToken", StatusCode::BAD_REQUEST),
        ("NoSuchBucket", StatusCode::NOT_FOUND),
        ("QuotaExceeded", StatusCode::FORBIDDEN),
        ("XMinioAdminBucketQuotaExceeded", StatusCode::BAD_REQUEST),
        ("XMinioStorageFull", StatusCode::INSUFFICIENT_STORAGE),
        ("AuthorizationHeaderMalformed", StatusCode::BAD_REQUEST),
        ("RequestTimeTooSkewed", StatusCode::FORBIDDEN),
        ("InvalidBucketName", StatusCode::BAD_REQUEST),
        ("PermanentRedirect", StatusCode::MOVED_PERMANENTLY),
        ("BadDigest", StatusCode::BAD_REQUEST),
        ("IncompleteBody", StatusCode::BAD_REQUEST),
        ("EntityTooLarge", StatusCode::BAD_REQUEST),
        ("RequestTimeout", StatusCode::BAD_REQUEST),
        (
            "XMinioServerNotInitialized",
            StatusCode::SERVICE_UNAVAILABLE,
        ),
        ("XMinioIAMNotInitialized", StatusCode::SERVICE_UNAVAILABLE),
        (
            "XMinioBucketMetadataNotInitialized",
            StatusCode::SERVICE_UNAVAILABLE,
        ),
        ("SlowDown", StatusCode::SERVICE_UNAVAILABLE),
        ("ServiceUnavailable", StatusCode::SERVICE_UNAVAILABLE),
        ("InternalError", StatusCode::INTERNAL_SERVER_ERROR),
    ] {
        for replay in [false, true] {
            let line = upload(Reply::Service(status, code), replay).await;
            assert!(line.contains("error=\"service\""), "{code}: category");
            assert!(
                line.contains(&format!("s3_code=\"{code}\"")),
                "{code}: code"
            );
            assert!(
                line.contains(&format!("http_status={}", status.as_u16())),
                "{code}: status"
            );
        }
    }
}

#[tokio::test]
async fn transport_failure_is_distinct_from_service_failure() {
    let line = upload(Reply::Disconnect, false).await;
    assert!(line.contains("error=\"transport\""));
    assert!(!line.contains("s3_code="));
    assert!(!line.contains("http_status="));
}

#[tokio::test]
async fn untrusted_codes_and_malformed_responses_do_not_escape_into_logs() {
    for code in ["InvalidArgument", UNSAFE_CODE, OPAQUE_CODE, ""] {
        let line = upload(Reply::Service(StatusCode::BAD_REQUEST, code), false).await;
        assert!(line.contains("s3_code=\"unknown\""));
        assert!(line.contains("http_status=400"));
    }
    let line = upload(Reply::Malformed, true).await;
    assert!(line.contains("http_status=400"));
    assert!(line.contains("error=\"service\""));
    assert!(line.contains("s3_code=\"unknown\""));
}

#[tokio::test]
async fn successful_retry_never_reports_a_terminal_failure_or_drop() {
    upload(Reply::RetryThenSuccess, false).await;
}

#[tokio::test]
async fn exhausted_retries_log_once_and_count_each_dropped_event_once() {
    let line = upload(Reply::RetryExhausted, true).await;
    assert!(line.contains("error=\"service\""));
    assert!(line.contains("s3_code=\"SlowDown\""));
    assert!(line.contains("http_status=503"));
}

#[tokio::test]
async fn client_timeout_logs_timeout_category_without_service_code_or_status() {
    let line = upload(Reply::Timeout, false).await;
    assert!(line.contains("error=\"timeout\""));
    assert!(!line.contains("s3_code="));
    assert!(!line.contains("http_status="));
}

#[test]
fn upload_diagnostic_classifies_all_non_service_sdk_error_variants() {
    let timeout_err: SdkError<PutObjectError> = SdkError::timeout_error("attempt timed out");
    assert_eq!(upload_diagnostic(&timeout_err), ("timeout", None));

    let dispatch_timeout: SdkError<PutObjectError> =
        SdkError::dispatch_failure(ConnectorError::timeout("connect timed out".into()));
    assert_eq!(upload_diagnostic(&dispatch_timeout), ("timeout", None));

    let dispatch_io: SdkError<PutObjectError> =
        SdkError::dispatch_failure(ConnectorError::io("connection reset".into()));
    assert_eq!(upload_diagnostic(&dispatch_io), ("transport", None));

    let construction: SdkError<PutObjectError> = SdkError::construction_failure("bad request");
    assert_eq!(upload_diagnostic(&construction), ("construction", None));

    let raw = Response::new(SmithyStatusCode::try_from(502).unwrap(), SdkBody::empty());
    let response_err: SdkError<PutObjectError> = SdkError::response_error("truncated body", raw);
    assert_eq!(upload_diagnostic(&response_err), ("response", None));
}
