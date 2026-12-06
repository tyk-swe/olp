use std::collections::HashMap;
use std::time::Duration;

use redis::aio::{ConnectionLike, ConnectionManager, ConnectionManagerConfig};
use redis::{AsyncConnectionConfig, Cmd, FromRedisValue, Pipeline, Value};

use super::config::Config;
use super::error::CommandError;

#[derive(Debug, Clone, PartialEq)]
pub enum PipelineReply {
    Value(Value),
    Refused(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SearchDocument {
    pub key: String,
    pub fields: HashMap<String, String>,
}

#[derive(Clone)]
pub struct Client {
    raw: redis::Client,
    manager: ConnectionManager,
    timeout: Duration,
}

impl Client {
    pub async fn open(config: &Config) -> Result<Self, CommandError> {
        let cm_config = ConnectionManagerConfig::new()
            .set_connection_timeout(Some(config.timeout()))
            .set_response_timeout(Some(config.timeout()));
        let manager = tokio::time::timeout(
            config.timeout(),
            config
                .client()
                .get_connection_manager_with_config(cm_config),
        )
        .await
        .map_err(|_| CommandError::timeout())?
        .map_err(CommandError::connection_failed)?;
        Ok(Self {
            raw: config.client().clone(),
            manager,
            timeout: config.timeout(),
        })
    }

    pub const fn timeout(&self) -> Duration {
        self.timeout
    }

    pub fn raw_client(&self) -> &redis::Client {
        &self.raw
    }

    pub fn connection(&self) -> ConnectionManager {
        self.manager.clone()
    }

    pub async fn ping(&self) -> Result<(), CommandError> {
        let _: String = self.execute(&redis::cmd("PING")).await?;
        Ok(())
    }

    pub async fn execute<T: FromRedisValue>(&self, cmd: &Cmd) -> Result<T, CommandError> {
        let mut conn = self.manager.clone();
        let reply = tokio::time::timeout(self.timeout, cmd.query_async(&mut conn))
            .await
            .map_err(|_| CommandError::timeout())?;
        reply.map_err(CommandError::from_redis)
    }

    pub async fn do_args(&self, args: &[&str]) -> Result<Value, CommandError> {
        let cmd = build_cmd(args)?;
        self.execute(&cmd).await
    }

    pub async fn do_blocking(
        &self,
        args: &[&str],
        timeout: Option<Duration>,
    ) -> Result<Value, CommandError> {
        let cmd = build_cmd(args)?;
        let async_cfg = AsyncConnectionConfig::new()
            .set_connection_timeout(Some(self.timeout))
            .set_response_timeout(None);
        let mut dedicated = tokio::time::timeout(
            self.timeout,
            self.raw
                .get_multiplexed_async_connection_with_config(&async_cfg),
        )
        .await
        .map_err(|_| CommandError::timeout())?
        .map_err(CommandError::from_redis)?;

        let future = cmd.query_async::<Value>(&mut dedicated);
        let reply = match timeout {
            Some(limit) => tokio::time::timeout(limit, future)
                .await
                .map_err(|_| CommandError::timeout())?,
            None => future.await,
        };
        reply.map_err(CommandError::from_redis)
    }

    pub async fn pipeline(
        &self,
        commands: &[Vec<String>],
    ) -> Result<Vec<PipelineReply>, CommandError> {
        if commands.is_empty() {
            return Ok(Vec::new());
        }
        let mut pipe = Pipeline::new();
        for args in commands {
            let Some((first, rest)) = args.split_first() else {
                return Err(CommandError::rejected("empty command in pipeline"));
            };
            let mut cmd = redis::cmd(first);
            for arg in rest {
                cmd.arg(arg);
            }
            pipe.add_command(cmd);
        }
        let mut conn = self.manager.clone();
        let responses = tokio::time::timeout(
            self.timeout,
            conn.req_packed_commands(&pipe, 0, commands.len()),
        )
        .await
        .map_err(|_| CommandError::timeout())?
        .map_err(CommandError::from_redis)?;

        Ok(responses
            .into_iter()
            .map(|value| match value {
                Value::ServerError(err) => PipelineReply::Refused(err.to_string()),
                other => PipelineReply::Value(other),
            })
            .collect())
    }

    pub async fn search(&self, args: &[&str]) -> Result<Vec<SearchDocument>, CommandError> {
        let mut cmd = redis::cmd("FT.SEARCH");
        for arg in args {
            cmd.arg(*arg);
        }
        let raw: Value = self.execute(&cmd).await?;
        parse_ft_search_reply(&raw)
    }
}

fn build_cmd(args: &[&str]) -> Result<Cmd, CommandError> {
    let Some((first, rest)) = args.split_first() else {
        return Err(CommandError::rejected("empty Valkey command"));
    };
    let mut cmd = redis::cmd(first);
    for arg in rest {
        cmd.arg(*arg);
    }
    Ok(cmd)
}

pub fn parse_ft_search_reply(value: &Value) -> Result<Vec<SearchDocument>, CommandError> {
    match value {
        Value::Map(entries) => parse_ft_search_resp3(entries),
        Value::Array(items) => Ok(parse_ft_search_resp2(items)),
        _ => Err(CommandError::rejected("unexpected FT.SEARCH reply shape")),
    }
}

fn parse_ft_search_resp3(entries: &[(Value, Value)]) -> Result<Vec<SearchDocument>, CommandError> {
    let mut results_val: Option<&Value> = None;
    for (key, val) in entries {
        let Some(name) = value_as_string(key) else {
            continue;
        };
        if name == "error"
            && let Value::Array(errors) = val
            && !errors.is_empty()
        {
            return Err(CommandError::rejected(
                "FT.SEARCH returned partial results with timeout/error",
            ));
        }
        if name == "results" {
            results_val = Some(val);
        }
    }
    let Some(Value::Array(items)) = results_val else {
        return Ok(Vec::new());
    };
    let mut docs = Vec::with_capacity(items.len());
    for item in items {
        let Value::Map(pairs) = item else {
            return Err(CommandError::rejected("invalid FT.SEARCH document entry"));
        };
        let mut id = String::new();
        let mut fields = HashMap::new();
        for (k, v) in pairs {
            match value_as_string(k).as_deref() {
                Some("id") => id = value_as_string(v).unwrap_or_default(),
                Some("extra_attributes") => {
                    if let Value::Map(attrs) = v {
                        for (ak, av) in attrs {
                            if let (Some(name), Some(val)) =
                                (value_as_string(ak), value_as_string(av))
                            {
                                fields.insert(name, val);
                            }
                        }
                    }
                }
                _ => {}
            }
        }
        docs.push(SearchDocument { key: id, fields });
    }
    Ok(docs)
}

fn parse_ft_search_resp2(items: &[Value]) -> Vec<SearchDocument> {
    if items.is_empty() {
        return Vec::new();
    }
    let mut docs = Vec::new();
    let mut index = 1;
    while index + 1 < items.len() {
        let key = value_as_string(&items[index]).unwrap_or_default();
        let mut fields = HashMap::new();
        if let Value::Array(kv) = &items[index + 1] {
            for [k_val, v_val] in kv.as_chunks::<2>().0 {
                if let (Some(k), Some(v)) = (value_as_string(k_val), value_as_string(v_val)) {
                    fields.insert(k, v);
                }
            }
        }
        docs.push(SearchDocument { key, fields });
        index += 2;
    }
    docs
}

fn value_as_string(value: &Value) -> Option<String> {
    match value {
        Value::SimpleString(s) => Some(s.clone()),
        Value::BulkString(bytes) => Some(String::from_utf8_lossy(bytes).into_owned()),
        Value::Int(n) => Some(n.to_string()),
        Value::Double(d) => Some(d.to_string()),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_ft_search_handles_resp2_resp3_and_rejects_timeout_errors() {
        let resp2 = Value::Array(vec![
            Value::Int(1),
            Value::SimpleString("entry".to_owned()),
            Value::Array(vec![
                Value::SimpleString("distance".to_owned()),
                Value::SimpleString("0".to_owned()),
            ]),
        ]);
        let docs = match parse_ft_search_reply(&resp2) {
            Ok(docs) => docs,
            Err(err) => panic!("resp2 parse failed: {err}"),
        };
        assert_eq!(docs.len(), 1);
        assert_eq!(docs[0].key, "entry");
        assert_eq!(
            docs[0].fields.get("distance").map(String::as_str),
            Some("0")
        );

        let resp3_ok = Value::Map(vec![
            (
                Value::SimpleString("total_results".to_owned()),
                Value::Int(1),
            ),
            (
                Value::SimpleString("results".to_owned()),
                Value::Array(vec![Value::Map(vec![
                    (
                        Value::SimpleString("id".to_owned()),
                        Value::SimpleString("entry".to_owned()),
                    ),
                    (
                        Value::SimpleString("extra_attributes".to_owned()),
                        Value::Map(vec![(
                            Value::SimpleString("distance".to_owned()),
                            Value::SimpleString("0".to_owned()),
                        )]),
                    ),
                ])]),
            ),
            (
                Value::SimpleString("error".to_owned()),
                Value::Array(Vec::new()),
            ),
        ]);
        let docs3 = match parse_ft_search_reply(&resp3_ok) {
            Ok(docs) => docs,
            Err(err) => panic!("resp3 parse failed: {err}"),
        };
        assert_eq!(docs3.len(), 1);
        assert_eq!(docs3[0].key, "entry");

        let resp3_timeout = Value::Map(vec![
            (
                Value::SimpleString("results".to_owned()),
                Value::Array(Vec::new()),
            ),
            (
                Value::SimpleString("error".to_owned()),
                Value::Array(vec![Value::SimpleString(
                    "Timeout limit was reached".to_owned(),
                )]),
            ),
        ]);
        assert!(parse_ft_search_reply(&resp3_timeout).is_err());
    }

    #[tokio::test]
    async fn open_stops_at_configured_timeout_against_silent_peer() {
        let listener = match tokio::net::TcpListener::bind("127.0.0.1:0").await {
            Ok(l) => l,
            Err(err) => panic!("bind failed: {err}"),
        };
        let addr = match listener.local_addr() {
            Ok(a) => a,
            Err(err) => panic!("local_addr failed: {err}"),
        };
        let _accept_task = tokio::spawn(async move {
            let _accepted = listener.accept().await;
            tokio::time::sleep(Duration::from_secs(5)).await;
        });
        let config =
            match Config::parse(&format!("redis://{addr}"), None, Duration::from_millis(80)) {
                Ok(c) => c,
                Err(err) => panic!("config failed: {err}"),
            };
        let started = tokio::time::Instant::now();
        let opened = Client::open(&config).await;
        assert!(opened.is_err());
        assert!(started.elapsed() < Duration::from_secs(1));
    }
}
