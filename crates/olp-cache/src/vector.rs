use crate::remote::CacheError;

pub const MAX_VECTOR_DIMENSIONS: usize = 65_536;

pub fn validate_vector(vector: &[f32]) -> Result<(), CacheError> {
    if vector.is_empty() || vector.len() > MAX_VECTOR_DIMENSIONS {
        return Err(CacheError::InvalidVector("invalid embedding dimensions"));
    }
    let mut norm = 0.0_f64;
    for &value in vector {
        let v = f64::from(value);
        if !v.is_finite() {
            return Err(CacheError::InvalidVector("non-finite embedding"));
        }
        norm += v * v;
    }
    if norm == 0.0 {
        return Err(CacheError::InvalidVector("zero embedding"));
    }
    Ok(())
}

pub fn encode_vector_le(vector: &[f32]) -> Vec<u8> {
    let mut bytes = Vec::with_capacity(vector.len() * 4);
    for &value in vector {
        bytes.extend_from_slice(&value.to_bits().to_le_bytes());
    }
    bytes
}

pub fn similarity_from_cosine_distance(distance: f64) -> f64 {
    1.0 - distance
}
