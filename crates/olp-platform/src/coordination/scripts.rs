use redis::{FromRedisValue, Script, ToRedisArgs};

use super::client::Client;
use super::error::CommandError;

#[derive(Debug, Clone)]
pub struct LuaScript {
    inner: Script,
}

impl LuaScript {
    pub fn new(source: &str) -> Self {
        Self {
            inner: Script::new(source),
        }
    }

    pub fn sha1(&self) -> &str {
        self.inner.get_hash()
    }

    pub async fn load(&self, client: &Client) -> Result<String, CommandError> {
        let mut conn = client.connection();
        tokio::time::timeout(client.timeout(), self.inner.load_async(&mut conn))
            .await
            .map_err(|_| CommandError::timeout())?
            .map_err(CommandError::from_redis)
    }

    pub async fn invoke<K, A, T>(
        &self,
        client: &Client,
        keys: &[K],
        args: &[A],
    ) -> Result<T, CommandError>
    where
        K: ToRedisArgs,
        A: ToRedisArgs,
        T: FromRedisValue,
    {
        let mut invocation = self.inner.prepare_invoke();
        for key in keys {
            invocation.key(key);
        }
        for arg in args {
            invocation.arg(arg);
        }
        let mut conn = client.connection();
        tokio::time::timeout(client.timeout(), invocation.invoke_async(&mut conn))
            .await
            .map_err(|_| CommandError::timeout())?
            .map_err(CommandError::from_redis)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn lua_script_computes_deterministic_sha1_hash() {
        let script = LuaScript::new("return redis.call('GET', KEYS[1])");
        assert_eq!(script.sha1().len(), 40);
        assert!(script.sha1().bytes().all(|b| b.is_ascii_hexdigit()));
        assert_eq!(
            script.sha1(),
            LuaScript::new("return redis.call('GET', KEYS[1])").sha1()
        );
    }
}
