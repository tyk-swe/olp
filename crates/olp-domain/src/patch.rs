use serde::{Deserialize, Deserializer, Serialize, Serializer};

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Patch<T> {
    #[default]
    Missing,
    Null,
    Value(T),
}

impl<T> Patch<T> {
    pub const fn is_missing(&self) -> bool {
        matches!(self, Self::Missing)
    }

    pub const fn is_null(&self) -> bool {
        matches!(self, Self::Null)
    }

    pub const fn is_present(&self) -> bool {
        !self.is_missing()
    }

    pub const fn as_ref(&self) -> Patch<&T> {
        match self {
            Self::Missing => Patch::Missing,
            Self::Null => Patch::Null,
            Self::Value(v) => Patch::Value(v),
        }
    }

    pub fn map<U>(self, f: impl FnOnce(T) -> U) -> Patch<U> {
        match self {
            Self::Missing => Patch::Missing,
            Self::Null => Patch::Null,
            Self::Value(v) => Patch::Value(f(v)),
        }
    }

    pub fn try_map<U, E>(self, f: impl FnOnce(T) -> Result<U, E>) -> Result<Patch<U>, E> {
        match self {
            Self::Missing => Ok(Patch::Missing),
            Self::Null => Ok(Patch::Null),
            Self::Value(v) => f(v).map(Patch::Value),
        }
    }

    pub fn apply_to(self, current: Option<T>) -> Option<T> {
        match self {
            Self::Missing => current,
            Self::Null => None,
            Self::Value(v) => Some(v),
        }
    }
}

impl<'de, T: Deserialize<'de>> Deserialize<'de> for Patch<T> {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        Option::<T>::deserialize(deserializer).map(|opt| match opt {
            Some(v) => Self::Value(v),
            None => Self::Null,
        })
    }
}

impl<T: Serialize> Serialize for Patch<T> {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        match self {
            Self::Missing | Self::Null => serializer.serialize_none(),
            Self::Value(v) => v.serialize(serializer),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[derive(Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
    struct Update {
        #[serde(default, skip_serializing_if = "Patch::is_missing")]
        name: Patch<String>,
    }

    #[test]
    fn distinguishes_missing_null_and_value() {
        let missing: Update = serde_json::from_str("{}").expect("valid json");
        assert_eq!(missing.name, Patch::Missing);
        assert_eq!(serde_json::to_string(&missing).expect("serialize"), "{}");

        let null: Update = serde_json::from_str(r#"{"name":null}"#).expect("valid json");
        assert_eq!(null.name, Patch::Null);
        assert_eq!(
            serde_json::to_string(&null).expect("serialize"),
            r#"{"name":null}"#
        );

        let value: Update = serde_json::from_str(r#"{"name":"olp"}"#).expect("valid json");
        assert_eq!(value.name, Patch::Value("olp".to_owned()));
        assert_eq!(
            value.name.apply_to(Some("old".to_owned())),
            Some("olp".to_owned())
        );
        assert_eq!(Patch::<String>::Null.apply_to(Some("old".to_owned())), None);
        assert_eq!(
            Patch::<String>::Missing.apply_to(Some("old".to_owned())),
            Some("old".to_owned())
        );
    }
}
