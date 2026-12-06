use std::io::{self, BufRead, BufReader, Read, Write};

use brotli::{CompressorWriter, Decompressor};
use flate2::Compression;
use flate2::read::{DeflateDecoder, GzDecoder, ZlibDecoder};
use flate2::write::{GzEncoder, ZlibEncoder};
use ruzstd::decoding::StreamingDecoder;
use ruzstd::encoding::{CompressionLevel, compress_to_vec};
use thiserror::Error;

const BROTLI_BUFFER_SIZE: usize = 4096;
const BROTLI_QUALITY: u32 = 4;
const BROTLI_LGWIN: u32 = 22;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum ContentEncoding {
    Identity,
    Gzip,
    Deflate,
    Brotli,
    Zstd,
}

impl ContentEncoding {
    pub fn parse(raw: &str) -> Result<Self, WireError> {
        let normalized = raw.trim().to_ascii_lowercase();
        match normalized.as_str() {
            "" | "identity" => Ok(Self::Identity),
            "gzip" => Ok(Self::Gzip),
            "deflate" => Ok(Self::Deflate),
            "br" => Ok(Self::Brotli),
            "zstd" => Ok(Self::Zstd),
            _ => Err(WireError::EncodingUnsupported(normalized)),
        }
    }

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Identity => "identity",
            Self::Gzip => "gzip",
            Self::Deflate => "deflate",
            Self::Brotli => "br",
            Self::Zstd => "zstd",
        }
    }
}

#[derive(Debug, Error)]
pub enum WireError {
    #[error("httpwire: body exceeds size limit of {limit} bytes")]
    BodyTooLarge { limit: u64 },
    #[error("httpwire: invalid content encoding: {0}")]
    EncodingInvalid(String),
    #[error("httpwire: unsupported content encoding: {0}")]
    EncodingUnsupported(String),
    #[error("httpwire: io error: {0}")]
    Io(#[from] io::Error),
}

pub struct BoundedDecoder<R> {
    inner: R,
    limit: u64,
    read: u64,
    encoded: bool,
}

impl<R: Read> BoundedDecoder<R> {
    pub const fn new(inner: R, max_bytes: u64, encoded: bool) -> Self {
        Self {
            inner,
            limit: max_bytes,
            read: 0,
            encoded,
        }
    }

    pub fn read_all(mut self) -> Result<Vec<u8>, WireError> {
        let mut out = Vec::new();
        let mut chunk = [0u8; 8192];
        loop {
            let n = match self.inner.read(&mut chunk) {
                Ok(0) => return Ok(out),
                Ok(n) => n,
                Err(err) if err.kind() == io::ErrorKind::Interrupted => continue,
                Err(err) => {
                    return Err(if self.encoded {
                        WireError::EncodingInvalid(err.to_string())
                    } else {
                        WireError::Io(err)
                    });
                }
            };
            let next = self.read.saturating_add(n as u64);
            if next > self.limit {
                return Err(WireError::BodyTooLarge { limit: self.limit });
            }
            self.read = next;
            out.extend_from_slice(&chunk[..n]);
        }
    }
}

impl<R: Read> Read for BoundedDecoder<R> {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        if buf.is_empty() {
            return Ok(0);
        }
        let remaining = self.limit.saturating_sub(self.read);
        let max_to_read = usize::try_from(remaining.saturating_add(1))
            .unwrap_or(usize::MAX)
            .min(buf.len());
        let n = self.inner.read(&mut buf[..max_to_read])?;
        let next = self.read.saturating_add(n as u64);
        if next > self.limit {
            return Err(io::Error::new(
                io::ErrorKind::FileTooLarge,
                format!("httpwire: body exceeds size limit of {} bytes", self.limit),
            ));
        }
        self.read = next;
        Ok(n)
    }
}

pub fn open_decoder<R: Read + 'static>(
    body: R,
    content_encoding: &str,
    max_bytes: u64,
) -> Result<BoundedDecoder<Box<dyn Read>>, WireError> {
    let encoding = ContentEncoding::parse(content_encoding)?;
    let encoded = encoding != ContentEncoding::Identity;
    let reader: Box<dyn Read> = match encoding {
        ContentEncoding::Identity => Box::new(body),
        ContentEncoding::Gzip => Box::new(GzDecoder::new(body)),
        ContentEncoding::Deflate => open_deflate_decoder(body)?,
        ContentEncoding::Brotli => Box::new(Decompressor::new(body, BROTLI_BUFFER_SIZE)),
        ContentEncoding::Zstd => {
            let decoder = StreamingDecoder::new(body)
                .map_err(|err| WireError::EncodingInvalid(err.to_string()))?;
            Box::new(decoder)
        }
    };
    Ok(BoundedDecoder::new(reader, max_bytes, encoded))
}

pub fn decode<R: Read + 'static>(
    body: R,
    content_encoding: &str,
    max_bytes: u64,
) -> Result<Vec<u8>, WireError> {
    let decoder = open_decoder(body, content_encoding, max_bytes)?;
    decoder.read_all()
}

pub fn encode(
    data: &[u8],
    encoding: ContentEncoding,
    max_output_bytes: Option<u64>,
) -> Result<Vec<u8>, WireError> {
    let encoded = match encoding {
        ContentEncoding::Identity => data.to_vec(),
        ContentEncoding::Gzip => {
            let mut encoder = GzEncoder::new(Vec::new(), Compression::default());
            encoder.write_all(data)?;
            encoder.finish()?
        }
        ContentEncoding::Deflate => {
            let mut encoder = ZlibEncoder::new(Vec::new(), Compression::default());
            encoder.write_all(data)?;
            encoder.finish()?
        }
        ContentEncoding::Brotli => {
            let mut out = Vec::new();
            {
                let mut encoder = CompressorWriter::new(
                    &mut out,
                    BROTLI_BUFFER_SIZE,
                    BROTLI_QUALITY,
                    BROTLI_LGWIN,
                );
                encoder.write_all(data)?;
                encoder.flush()?;
            }
            out
        }
        ContentEncoding::Zstd => compress_to_vec(data, CompressionLevel::Fastest),
    };
    if let Some(limit) = max_output_bytes
        && (encoded.len() as u64) > limit
    {
        return Err(WireError::BodyTooLarge { limit });
    }
    Ok(encoded)
}

fn open_deflate_decoder<R: Read + 'static>(body: R) -> Result<Box<dyn Read>, WireError> {
    let mut buffered = BufReader::new(body);
    let header = buffered
        .fill_buf()
        .map_err(|err| WireError::EncodingInvalid(err.to_string()))?;
    if is_zlib_header(header) {
        Ok(Box::new(ZlibDecoder::new(buffered)))
    } else {
        Ok(Box::new(DeflateDecoder::new(buffered)))
    }
}

const fn is_zlib_header(header: &[u8]) -> bool {
    if header.len() < 2 {
        return false;
    }
    let cmf = header[0];
    let flg = header[1];
    (cmf & 0x0f) == 8 && (cmf >> 4) <= 7 && (((cmf as u16) << 8) | (flg as u16)).is_multiple_of(31)
}

#[cfg(test)]
mod tests {
    use super::*;
    use flate2::write::DeflateEncoder;

    #[test]
    fn round_trips_all_supported_encodings_and_raw_deflate() {
        let payload =
            b"{\"model\":\"gpt-5\",\"prompt\":\"hello world repeated hello world\"}".repeat(32);

        for encoding in [
            ContentEncoding::Identity,
            ContentEncoding::Gzip,
            ContentEncoding::Deflate,
            ContentEncoding::Brotli,
            ContentEncoding::Zstd,
        ] {
            let Ok(compressed) = encode(&payload, encoding, None) else {
                panic!("encode failed for {encoding:?}");
            };
            let Ok(decoded) = decode(
                io::Cursor::new(compressed),
                encoding.as_str(),
                payload.len() as u64,
            ) else {
                panic!("decode failed for {encoding:?}");
            };
            assert_eq!(decoded, payload);
        }

        let mut raw_deflate = DeflateEncoder::new(Vec::new(), Compression::default());
        assert!(raw_deflate.write_all(&payload).is_ok());
        let Ok(raw_bytes) = raw_deflate.finish() else {
            panic!("raw deflate finish failed");
        };
        let Ok(decoded_raw) = decode(io::Cursor::new(raw_bytes), "deflate", payload.len() as u64)
        else {
            panic!("raw deflate decode failed");
        };
        assert_eq!(decoded_raw, payload);
    }

    #[test]
    fn rejects_decompression_bombs_without_expanding_past_cap() {
        let bomb_plain = vec![b'A'; 256 * 1024];
        for encoding in [
            ContentEncoding::Gzip,
            ContentEncoding::Deflate,
            ContentEncoding::Brotli,
            ContentEncoding::Zstd,
        ] {
            let Ok(compressed) = encode(&bomb_plain, encoding, None) else {
                panic!("bomb encode failed for {encoding:?}");
            };
            assert!(compressed.len() < 4096);
            let result = decode(io::Cursor::new(compressed.clone()), encoding.as_str(), 1024);
            assert!(
                matches!(result, Err(WireError::BodyTooLarge { limit: 1024 })),
                "expected BodyTooLarge for {encoding:?}, got {result:?}"
            );

            let Ok(mut stream) = open_decoder(io::Cursor::new(compressed), encoding.as_str(), 1024)
            else {
                panic!("open_decoder failed for {encoding:?}");
            };
            let mut sink = Vec::new();
            let stream_err = stream.read_to_end(&mut sink);
            assert!(stream_err.is_err());
            assert!(sink.len() <= 1024);
        }
    }

    #[test]
    fn rejects_unsupported_and_corrupt_encodings() {
        assert!(matches!(
            decode(io::Cursor::new(b"abc".to_vec()), "lz4", 1024),
            Err(WireError::EncodingUnsupported(_))
        ));
        assert!(matches!(
            decode(io::Cursor::new(b"not-gzip".to_vec()), "gzip", 1024),
            Err(WireError::EncodingInvalid(_))
        ));
        assert!(matches!(
            decode(io::Cursor::new(b"not-zstd".to_vec()), "zstd", 1024),
            Err(WireError::EncodingInvalid(_))
        ));
    }
}
