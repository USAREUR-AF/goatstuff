// SPDX-License-Identifier: Apache-2.0
//
// Feed trace (ADR 1365): for one key, which sites asked for it, and does it
// arrive at each?
//
// Panoscope opens one short client session to each site's router. A first pass
// reads every router's own subscriber table; a second pass listens, only at the
// sites that asked, for a bounded window. `classify` turns the two into one
// state per site and holds every rule about what counts as evidence.
//
// What a router's table says (measured on zenohd 1.9.0, two linked routers,
// subscriber at B):
//   at B:  {"clients":[<subscriber>],"routers":[B]}   B has local demand
//   at A:  {"clients":[],"routers":[B]}               B's demand reached A
// A store appears in `clients` under the router's own id. The timestamp of a
// sample carries the id of the router that first stamped it, so a sample can be
// attributed to the site it came from.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use panoscope_core::census::{
    census_sources, parse_resource_key, ResourceRole, CENSUS_SELECTORS,
};
use serde::Serialize;
use zenoh::key_expr::KeyExpr;

use crate::config::TlsConfig;

const OPEN_TIMEOUT: Duration = Duration::from_secs(5);
const TABLE_TIMEOUT: Duration = Duration::from_secs(3);
pub const DEFAULT_WINDOW_SECS: u64 = 10;
pub const MAX_WINDOW_SECS: u64 = 30;

/// The routers a trace reads, one per site, from `PANOSCOPE_SITE_ROUTERS`.
#[derive(Debug, Default)]
pub struct TraceRouters {
    pub sites: Vec<SiteRouter>,
    pub tls: TlsConfig,
    /// One trace at a time: a second trace would read the first one's
    /// listening subscription as demand.
    running: tokio::sync::Mutex<()>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SiteRouter {
    pub site: String,
    pub endpoint: String,
}

impl TraceRouters {
    pub fn new(sites: Vec<SiteRouter>, tls: TlsConfig) -> Self {
        Self { sites, tls, running: tokio::sync::Mutex::new(()) }
    }
}

/// Parse `site=endpoint,site=endpoint`. A malformed or repeated entry is an
/// error: a site dropped without notice would be missing from every trace.
pub fn parse_site_routers(raw: &str) -> anyhow::Result<Vec<SiteRouter>> {
    let mut out: Vec<SiteRouter> = Vec::new();
    for entry in raw.split(',').map(str::trim).filter(|e| !e.is_empty()) {
        let (site, endpoint) = entry
            .split_once('=')
            .map(|(s, e)| (s.trim(), e.trim()))
            .filter(|(s, e)| !s.is_empty() && !e.is_empty())
            .ok_or_else(|| anyhow::anyhow!("`{entry}` is not `site=endpoint`"))?;
        anyhow::ensure!(!out.iter().any(|r| r.site == site), "site `{site}` is listed twice");
        out.push(SiteRouter { site: site.into(), endpoint: endpoint.into() });
    }
    Ok(out)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum SiteState {
    /// Asked for, and arriving from every site that publishes it.
    Green,
    /// Asked for, the request reached the publishing site, nothing arrived.
    Amber,
    /// Asked for, and the request did not reach the publishing site.
    Red,
    /// Not determined.
    Grey,
    /// The router answered and nothing at this site asks for the key.
    NotAsked,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum AskedBy {
    Subscriber,
    Store,
}

#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord, Serialize)]
pub struct Asked {
    pub key: String,
    pub by: AskedBy,
}

#[derive(Debug, Clone, Serialize)]
pub struct SiteTrace {
    pub site: String,
    pub state: SiteState,
    pub reason: String,
    pub asked: Vec<Asked>,
    /// Catch-all subscriptions here that also match. They see this site's own
    /// traffic and ask no other site for anything (ADR 1365 decision 2).
    pub catch_all: Vec<String>,
    /// Samples heard in the window, by the site they came from.
    pub arrived: BTreeMap<String, u64>,
    /// Samples whose timestamp names no configured router.
    pub arrived_unattributed: u64,
}

#[derive(Debug, Clone, Serialize)]
pub struct TraceReport {
    pub key: String,
    /// Sites that publish the key: the caller's `home`, else every site whose
    /// router lists a local publisher for it.
    pub published_at: Vec<String>,
    pub window_secs: u64,
    pub generated_at_ms: u64,
    pub sites: Vec<SiteTrace>,
}

/// One resource row of a router's own table.
#[derive(Debug, Clone)]
struct Decl {
    key: String,
    /// Local endpoints: subscribers, publishers, or the router's own stores.
    endpoints: Vec<String>,
    /// Routers whose demand this router holds.
    routers: Vec<String>,
}

#[derive(Debug, Clone, Default)]
struct RouterTable {
    zid: String,
    subscribers: Vec<Decl>,
    publishers: Vec<Decl>,
}

#[derive(Debug, Clone, Default)]
struct Arrivals {
    /// Samples by the router id in their timestamp.
    by_router: BTreeMap<String, u64>,
    unstamped: u64,
}

type Observed = (String, Result<RouterTable, String>);

pub fn intersects(a: &str, b: &str) -> bool {
    matches!((KeyExpr::try_from(a), KeyExpr::try_from(b)), (Ok(a), Ok(b)) if a.intersects(&b))
}

fn includes(outer: &str, inner: &str) -> bool {
    matches!((KeyExpr::try_from(outer), KeyExpr::try_from(inner)), (Ok(a), Ok(b)) if a.includes(&b))
}

/// A subscription that names no root: it stays at its own router.
fn is_catch_all(key: &str) -> bool {
    matches!(key.split('/').next(), Some("*" | "**"))
}

impl RouterTable {
    fn matching<'a>(&'a self, key: &'a str) -> impl Iterator<Item = &'a Decl> {
        self.subscribers.iter().filter(move |d| intersects(&d.key, key))
    }

    fn asked(&self, key: &str) -> Vec<Asked> {
        let mut out = BTreeSet::new();
        for d in self.matching(key).filter(|d| !is_catch_all(&d.key)) {
            for zid in &d.endpoints {
                let by = if *zid == self.zid { AskedBy::Store } else { AskedBy::Subscriber };
                out.insert(Asked { key: d.key.clone(), by });
            }
        }
        out.into_iter().collect()
    }

    fn catch_all(&self, key: &str) -> Vec<String> {
        let keys: BTreeSet<_> = self
            .matching(key)
            .filter(|d| is_catch_all(&d.key) && !d.endpoints.is_empty())
            .map(|d| d.key.clone())
            .collect();
        keys.into_iter().collect()
    }

    fn publishes(&self, key: &str) -> bool {
        self.publishers.iter().any(|d| !d.endpoints.is_empty() && intersects(&d.key, key))
    }

    /// Did demand for `key` from the router `zid` reach this router?
    fn holds_demand_of(&self, zid: &str, key: &str) -> bool {
        self.matching(key).any(|d| !is_catch_all(&d.key) && d.routers.iter().any(|r| r == zid))
    }
}

/// What to listen on at a site: never wider than what the site already asked
/// for, so listening pulls nothing across a link that was not crossing it.
fn listen_keys(key: &str, asked: &[Asked]) -> Vec<String> {
    if asked.iter().any(|a| includes(&a.key, key)) {
        return vec![key.to_string()];
    }
    let keys: BTreeSet<_> = asked.iter().map(|a| a.key.clone()).collect();
    keys.into_iter().collect()
}

fn classify(
    key: &str,
    home: Option<&str>,
    window_secs: u64,
    observed: &[Observed],
    arrivals: &BTreeMap<String, Result<Arrivals, String>>,
) -> TraceReport {
    let table_of = |site: &str| {
        observed.iter().find(|(s, _)| s == site).and_then(|(_, t)| t.as_ref().ok())
    };
    let site_of = |zid: &str| {
        observed
            .iter()
            .find(|(_, t)| t.as_ref().is_ok_and(|t| t.zid == zid))
            .map(|(s, _)| s.clone())
    };
    let published_at: Vec<String> = match home {
        Some(h) => vec![h.to_string()],
        None => observed
            .iter()
            .filter(|(_, t)| t.as_ref().is_ok_and(|t| t.publishes(key)))
            .map(|(s, _)| s.clone())
            .collect(),
    };

    let sites = observed
        .iter()
        .map(|(site, table)| {
            let mut row = SiteTrace {
                site: site.clone(),
                state: SiteState::Grey,
                reason: String::new(),
                asked: Vec::new(),
                catch_all: Vec::new(),
                arrived: BTreeMap::new(),
                arrived_unattributed: 0,
            };
            let table = match table {
                Ok(t) => t,
                Err(e) => {
                    row.reason = e.clone();
                    return row;
                }
            };
            row.asked = table.asked(key);
            row.catch_all = table.catch_all(key);
            if row.asked.is_empty() {
                row.state = SiteState::NotAsked;
                row.reason = "nothing at this site asks for the key".into();
                return row;
            }
            let heard = match arrivals.get(site) {
                Some(Ok(a)) => a,
                Some(Err(e)) => {
                    row.reason = e.clone();
                    return row;
                }
                None => {
                    row.reason = "the site was not listened to".into();
                    return row;
                }
            };
            row.arrived_unattributed = heard.unstamped;
            for (zid, n) in &heard.by_router {
                match site_of(zid) {
                    Some(s) => *row.arrived.entry(s).or_default() += n,
                    None => row.arrived_unattributed += n,
                }
            }
            (row.state, row.reason) =
                state_of(site, table, key, &published_at, &row, &table_of);
            row
        })
        .collect();

    TraceReport {
        key: key.to_string(),
        published_at,
        window_secs,
        generated_at_ms: crate::model::now_ms(),
        sites,
    }
}

fn state_of<'a>(
    site: &str,
    table: &RouterTable,
    key: &str,
    published_at: &[String],
    row: &SiteTrace,
    table_of: &impl Fn(&str) -> Option<&'a RouterTable>,
) -> (SiteState, String) {
    let any = row.arrived_unattributed > 0 || !row.arrived.is_empty();
    if published_at.is_empty() {
        return if any {
            (SiteState::Green, "arriving".into())
        } else {
            (
                SiteState::Grey,
                "nothing arrived, and no router lists a publisher for the key; name its home site"
                    .into(),
            )
        };
    }
    // A site's own samples do not show that another site's data arrives.
    let remote: Vec<&String> = published_at.iter().filter(|s| *s != site).collect();
    let local_too = remote.len() != published_at.len();
    if remote.is_empty() {
        return if any {
            (SiteState::Green, "arriving; published at this site".into())
        } else {
            (SiteState::Amber, "published at this site, and nothing was heard in the window".into())
        };
    }
    let (mut not_reached, mut silent, mut unknown) = (Vec::new(), Vec::new(), Vec::new());
    for origin in &remote {
        // With one remote publisher and none here, a sample that names no
        // known router can only have come from that publisher.
        let sole = remote.len() == 1 && !local_too && row.arrived_unattributed > 0;
        if row.arrived.contains_key(*origin) || sole {
            continue;
        }
        match table_of(origin) {
            None => unknown.push(origin.as_str()),
            Some(t) if t.holds_demand_of(&table.zid, key) => silent.push(origin.as_str()),
            Some(_) => not_reached.push(origin.as_str()),
        }
    }
    if !not_reached.is_empty() {
        (SiteState::Red, format!("the request did not reach {}", not_reached.join(", ")))
    } else if !unknown.is_empty() {
        (
            SiteState::Grey,
            format!("nothing arrived from {}, whose router did not answer", unknown.join(", ")),
        )
    } else if !silent.is_empty() && row.arrived_unattributed > 0 {
        (
            SiteState::Grey,
            format!(
                "samples arrived that name no known router; cannot tell whether they came from {}",
                silent.join(", ")
            ),
        )
    } else if !silent.is_empty() {
        (
            SiteState::Amber,
            format!("the request reached {}, and nothing arrived in the window", silent.join(", ")),
        )
    } else {
        (SiteState::Green, "arriving".into())
    }
}

/// Every site grey with one reason: the trace did not run.
pub fn not_run(routers: &TraceRouters, key: &str, window_secs: u64, reason: &str) -> TraceReport {
    let observed: Vec<Observed> =
        routers.sites.iter().map(|r| (r.site.clone(), Err(reason.to_string()))).collect();
    classify(key, None, window_secs, &observed, &BTreeMap::new())
}

async fn open(endpoint: &str, tls: &TlsConfig) -> Result<zenoh::Session, String> {
    let mut config = zenoh::Config::default();
    let endpoints = serde_json::json!([endpoint]).to_string();
    for (k, v) in [
        ("mode", "\"client\""),
        ("connect/endpoints", endpoints.as_str()),
        ("scouting/multicast/enabled", "false"),
    ] {
        config.insert_json5(k, v).map_err(|e| format!("invalid zenoh config `{k}`: {e}"))?;
    }
    panoscope_core::apply_tls_to_zenoh_config(&mut config, tls)
        .map_err(|e| format!("invalid zenoh TLS config: {e}"))?;
    match tokio::time::timeout(OPEN_TIMEOUT, zenoh::open(config)).await {
        Ok(Ok(s)) => Ok(s),
        Ok(Err(e)) => {
            tracing::warn!(endpoint, error = %e, "feed trace: router not reached");
            Err("the router could not be reached".into())
        }
        Err(_) => Err("the router did not answer in time".into()),
    }
}

async fn read_table(session: &zenoh::Session) -> Result<RouterTable, String> {
    let zid = session
        .info()
        .routers_zid()
        .await
        .next()
        .map(|z| z.to_string())
        .ok_or("the session is connected to no router")?;
    let own = session.zid().to_string();
    let mut table = RouterTable { zid, ..Default::default() };
    for selector in CENSUS_SELECTORS {
        let replies = session
            .get(selector)
            .timeout(TABLE_TIMEOUT)
            .await
            .map_err(|e| format!("reading the router's table failed: {e}"))?;
        while let Ok(reply) = replies.recv_async().await {
            let Ok(sample) = reply.result() else { continue };
            let Some((role, owner, key)) = parse_resource_key(sample.key_expr().as_str()) else {
                continue;
            };
            // Other routers may answer through this one; each is read through
            // its own session.
            if owner != table.zid {
                continue;
            }
            let Ok(json) =
                serde_json::from_slice::<serde_json::Value>(&sample.payload().to_bytes())
            else {
                continue;
            };
            let decl = Decl {
                key,
                endpoints: census_sources(&json).into_iter().filter(|z| *z != own).collect(),
                routers: json["routers"]
                    .as_array()
                    .into_iter()
                    .flatten()
                    .filter_map(|v| v.as_str().map(str::to_string))
                    .collect(),
            };
            match role {
                ResourceRole::Subscriber => table.subscribers.push(decl),
                ResourceRole::Publisher => table.publishers.push(decl),
            }
        }
    }
    // A router that refuses the read and a router with no subscriber at all
    // look the same here, so an empty table is not evidence of no demand.
    if table.subscribers.is_empty() {
        return Err("the router returned no subscriber table".into());
    }
    Ok(table)
}

/// Run one trace. The caller holds a fabric-probe permit (ADR 1123).
pub async fn run(
    routers: &TraceRouters,
    key: &str,
    home: Option<&str>,
    window_secs: u64,
) -> TraceReport {
    let Ok(_running) = routers.running.try_lock() else {
        return not_run(routers, key, window_secs, "another trace is running; try again");
    };
    let opened = futures::future::join_all(routers.sites.iter().map(|r| async {
        match open(&r.endpoint, &routers.tls).await {
            Ok(session) => {
                let table = read_table(&session).await;
                (r.site.clone(), Some(session), table)
            }
            Err(e) => (r.site.clone(), None, Err(e)),
        }
    }))
    .await;

    let mut observed: Vec<Observed> = Vec::new();
    let mut sessions = Vec::new();
    for (site, session, table) in opened {
        observed.push((site.clone(), table));
        sessions.extend(session.map(|s| (site, s)));
    }

    // Listening starts after every table is read, so it is in none of them.
    let mut heard: BTreeMap<String, Result<Arc<Mutex<Arrivals>>, String>> = BTreeMap::new();
    for (site, session) in &sessions {
        let Some((_, Ok(table))) = observed.iter().find(|(s, _)| s == site) else { continue };
        let asked = table.asked(key);
        if asked.is_empty() {
            continue;
        }
        let count = Arc::new(Mutex::new(Arrivals::default()));
        let mut result = Ok(count.clone());
        for listen in listen_keys(key, &asked) {
            let (count, wanted) = (count.clone(), key.to_string());
            let declared = session
                .declare_subscriber(listen)
                .callback(move |sample| {
                    if !intersects(sample.key_expr().as_str(), &wanted) {
                        return;
                    }
                    let mut a = count.lock().unwrap_or_else(|e| e.into_inner());
                    match sample.timestamp() {
                        Some(t) => *a.by_router.entry(t.get_id().to_string()).or_default() += 1,
                        None => a.unstamped += 1,
                    }
                })
                .background()
                .await;
            if let Err(e) = declared {
                result = Err(format!("listening at this site failed: {e}"));
                break;
            }
        }
        heard.insert(site.clone(), result);
    }

    // Stop as soon as every site that asked is green.
    let deadline = tokio::time::Instant::now() + Duration::from_secs(window_secs);
    let report = loop {
        let arrivals = heard
            .iter()
            .map(|(site, a)| {
                let a = a.as_ref().map_err(Clone::clone).map(|a| {
                    a.lock().unwrap_or_else(|e| e.into_inner()).clone()
                });
                (site.clone(), a)
            })
            .collect();
        let report = classify(key, home, window_secs, &observed, &arrivals);
        let settled = report.sites.iter().all(|s| {
            matches!(s.state, SiteState::Green | SiteState::NotAsked) || !heard.contains_key(&s.site)
        });
        if settled || tokio::time::Instant::now() >= deadline {
            break report;
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
    };
    futures::future::join_all(sessions.iter().map(|(_, s)| async { s.close().await.ok() })).await;
    report
}

#[cfg(test)]
mod tests {
    use super::*;

    const KEY: &str = "acme/radar/v1";

    fn decl(key: &str, endpoints: &[&str], routers: &[&str]) -> Decl {
        let own = |v: &[&str]| v.iter().map(|s| s.to_string()).collect();
        Decl { key: key.into(), endpoints: own(endpoints), routers: own(routers) }
    }

    fn table(zid: &str, subscribers: Vec<Decl>, publishers: Vec<Decl>) -> Result<RouterTable, String> {
        Ok(RouterTable { zid: zid.into(), subscribers, publishers })
    }

    /// `north` publishes the key; `south` subscribes to `acme/**`.
    fn two_sites(reached: bool) -> Vec<Observed> {
        let at_north: &[&str] = if reached { &["bb"] } else { &[] };
        vec![
            ("north".into(), table("aa", vec![decl("acme/**", &[], at_north)], vec![decl(KEY, &["p1"], &[])])),
            ("south".into(), table("bb", vec![decl("acme/**", &["c1"], &["bb"])], vec![])),
        ]
    }

    fn heard(site: &str, by: &[(&str, u64)], unstamped: u64) -> BTreeMap<String, Result<Arrivals, String>> {
        let by_router = by.iter().map(|(z, n)| (z.to_string(), *n)).collect();
        BTreeMap::from([(site.to_string(), Ok(Arrivals { by_router, unstamped }))])
    }

    fn at<'a>(r: &'a TraceReport, site: &str) -> &'a SiteTrace {
        r.sites.iter().find(|s| s.site == site).unwrap()
    }

    #[test]
    fn green_when_the_publishing_sites_sample_arrives() {
        let r = classify(KEY, None, 10, &two_sites(true), &heard("south", &[("aa", 3)], 0));
        assert_eq!(r.published_at, ["north"]);
        assert_eq!(at(&r, "south").state, SiteState::Green);
        assert_eq!(at(&r, "south").arrived["north"], 3);
        assert_eq!(at(&r, "north").state, SiteState::NotAsked);
    }

    #[test]
    fn amber_when_the_request_reached_home_and_nothing_arrived() {
        let r = classify(KEY, None, 10, &two_sites(true), &heard("south", &[], 0));
        assert_eq!(at(&r, "south").state, SiteState::Amber);
    }

    #[test]
    fn red_when_the_request_did_not_reach_home() {
        let r = classify(KEY, None, 10, &two_sites(false), &heard("south", &[], 0));
        assert_eq!(at(&r, "south").state, SiteState::Red);
        assert!(at(&r, "south").reason.contains("north"));
    }

    #[test]
    fn grey_when_the_asking_router_does_not_answer() {
        let mut o = two_sites(true);
        o[1].1 = Err("the router did not answer in time".into());
        let r = classify(KEY, None, 10, &o, &BTreeMap::new());
        assert_eq!(at(&r, "south").state, SiteState::Grey);
    }

    #[test]
    fn grey_when_the_home_router_does_not_answer() {
        let mut o = two_sites(true);
        o[0].1 = Err("the router did not answer in time".into());
        let r = classify(KEY, Some("north"), 10, &o, &heard("south", &[], 0));
        assert_eq!(at(&r, "south").state, SiteState::Grey);
    }

    #[test]
    fn grey_when_the_home_site_is_unknown_and_nothing_arrived() {
        let mut o = two_sites(true);
        o[0].1.as_mut().unwrap().publishers.clear();
        let silent = classify(KEY, None, 10, &o, &heard("south", &[], 0));
        assert_eq!(at(&silent, "south").state, SiteState::Grey);
        let named = classify(KEY, Some("north"), 10, &o, &heard("south", &[], 0));
        assert_eq!(at(&named, "south").state, SiteState::Amber);
    }

    #[test]
    fn grey_for_every_site_when_the_trace_did_not_run() {
        let routers = TraceRouters::new(
            parse_site_routers("north=tcp/a:7447,south=tcp/b:7447").unwrap(),
            TlsConfig::default(),
        );
        let r = not_run(&routers, KEY, 10, "busy");
        assert_eq!(r.sites.len(), 2);
        assert!(r.sites.iter().all(|s| s.state == SiteState::Grey && s.reason == "busy"));
    }

    /// `ops/fabric/health/**` is published at every site: a site hearing only
    /// itself must not read as hearing the others.
    #[test]
    fn a_sites_own_samples_do_not_count_as_arrival_from_another_site() {
        let key = "ops/fabric/health/**";
        let side = |zid: &str, other: &str| {
            table(
                zid,
                vec![decl("ops/**", &[zid], &[zid, other])],
                vec![decl("ops/fabric/health/x", &["p"], &[])],
            )
        };
        let o = vec![("north".to_string(), side("aa", "bb")), ("south".to_string(), side("bb", "aa"))];
        let own = classify(key, None, 10, &o, &heard("south", &[("bb", 9)], 0));
        assert_eq!(at(&own, "south").state, SiteState::Amber);
        assert_eq!(at(&own, "south").asked, [Asked { key: "ops/**".into(), by: AskedBy::Store }]);
        let unknown = classify(key, None, 10, &o, &heard("south", &[("bb", 9)], 1));
        assert_eq!(at(&unknown, "south").state, SiteState::Grey);
        let both = classify(key, None, 10, &o, &heard("south", &[("bb", 9), ("aa", 1)], 0));
        assert_eq!(at(&both, "south").state, SiteState::Green);
    }

    #[test]
    fn an_unstamped_sample_counts_only_when_one_remote_site_publishes() {
        let r = classify(KEY, None, 10, &two_sites(true), &heard("south", &[], 1));
        assert_eq!(at(&r, "south").state, SiteState::Green);
    }

    #[test]
    fn a_catch_all_is_shown_and_is_not_a_request() {
        let mut o = two_sites(true);
        o[1].1.as_mut().unwrap().subscribers = vec![decl("**", &["c1"], &["bb"]), decl("*/**", &["c2"], &["bb"])];
        let r = classify(KEY, None, 10, &o, &BTreeMap::new());
        assert_eq!(at(&r, "south").state, SiteState::NotAsked);
        assert_eq!(at(&r, "south").catch_all, ["**", "*/**"]);
    }

    #[test]
    fn listening_is_never_wider_than_the_request() {
        let asked = |k: &str| vec![Asked { key: k.into(), by: AskedBy::Subscriber }];
        assert_eq!(listen_keys("acme/radar/v1", &asked("acme/**")), ["acme/radar/v1"]);
        assert_eq!(listen_keys("acme/**", &asked("acme/radar/v1")), ["acme/radar/v1"]);
    }

    #[test]
    fn site_routers_parse_or_fail_loudly() {
        assert!(parse_site_routers(" ").unwrap().is_empty());
        assert_eq!(
            parse_site_routers("north=tls/a:7447, ").unwrap(),
            [SiteRouter { site: "north".into(), endpoint: "tls/a:7447".into() }]
        );
        assert!(parse_site_routers("north").is_err());
        assert!(parse_site_routers("north=tcp/a:1,north=tcp/b:1").is_err());
    }
}
