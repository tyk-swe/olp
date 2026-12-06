use std::future::Future;
use std::pin::Pin;

use olp_platform::coordination::{Client as ValkeyClient, CommandError, PipelineReply};

pub type WriteFuture<'a> = Pin<Box<dyn Future<Output = Result<(), String>> + Send + 'a>>;
pub type WriteBatchFuture<'a> =
    Pin<Box<dyn Future<Output = Result<Vec<Result<(), String>>, String>> + Send + 'a>>;

pub trait StreamWriter: Send + Sync + 'static {
    fn xadd<'a>(&'a self, stream: &'a str, payload: &'a [u8]) -> WriteFuture<'a>;

    fn xadd_batch<'a>(&'a self, stream: &'a str, payloads: &'a [Vec<u8>]) -> WriteBatchFuture<'a> {
        Box::pin(async move {
            let mut results = Vec::with_capacity(payloads.len());
            for payload in payloads {
                results.push(self.xadd(stream, payload).await);
            }
            Ok(results)
        })
    }
}

impl StreamWriter for ValkeyClient {
    fn xadd<'a>(&'a self, stream: &'a str, payload: &'a [u8]) -> WriteFuture<'a> {
        Box::pin(async move {
            olp_platform::coordination::streams::xadd(self, stream, &[("event", payload)])
                .await
                .map(|_| ())
                .map_err(|err: CommandError| err.to_string())
        })
    }

    fn xadd_batch<'a>(&'a self, stream: &'a str, payloads: &'a [Vec<u8>]) -> WriteBatchFuture<'a> {
        Box::pin(async move {
            let commands: Vec<Vec<String>> = payloads
                .iter()
                .map(|p| {
                    vec![
                        "XADD".to_owned(),
                        stream.to_owned(),
                        "*".to_owned(),
                        "event".to_owned(),
                        String::from_utf8_lossy(p).into_owned(),
                    ]
                })
                .collect();
            let replies = self
                .pipeline(&commands)
                .await
                .map_err(|err| err.to_string())?;
            Ok(replies
                .into_iter()
                .map(|reply| match reply {
                    PipelineReply::Value(_) => Ok(()),
                    PipelineReply::Refused(msg) => Err(msg),
                })
                .collect())
        })
    }
}
