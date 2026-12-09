//! Shared TLS profile for direct connections and both layers of owner tunnels.
use crate::BoxError;
use rustls::{
    NamedGroup, RootCertStore, SignatureScheme,
    crypto::{CryptoProvider, WebPkiSupportedAlgorithms, aws_lc_rs},
    pki_types::{CertificateDer, pem::PemObject},
};
use std::{fs::File, io::Read, path::Path, sync::Arc};
use x509_cert::{
    Certificate,
    der::{Decode, asn1::ObjectIdentifier},
};

const ML_DSA_65: ObjectIdentifier = ObjectIdentifier::new_unwrap("2.16.840.1.101.3.4.3.18");
const MAX_CA_FILE_BYTES: u64 = 1024 * 1024;

/// Prefer hybrid key establishment in compatibility mode. In strict mode
/// WebPKI must validate every certificate signature and CertificateVerify
/// using the single approved ML-DSA scheme.
pub fn provider(strict: bool) -> Result<Arc<CryptoProvider>, BoxError> {
    let mut provider = aws_lc_rs::default_provider();
    provider
        .kx_groups
        .sort_by_key(|group| group.name() != NamedGroup::X25519MLKEM768);
    if strict {
        provider.kx_groups = vec![aws_lc_rs::kx_group::X25519MLKEM768];
        let mapping = provider
            .signature_verification_algorithms
            .mapping
            .iter()
            .find(|(scheme, _)| *scheme == SignatureScheme::ML_DSA_65)
            .ok_or("TLS provider does not support ML-DSA-65")?;
        provider.signature_verification_algorithms = WebPkiSupportedAlgorithms {
            all: mapping.1,
            mapping: std::slice::from_ref(mapping),
        };
    }
    Ok(Arc::new(provider))
}

fn ml_dsa_public(cert: &Certificate) -> bool {
    let algorithm = &cert.tbs_certificate().subject_public_key_info().algorithm;
    algorithm.oid == ML_DSA_65 && algorithm.parameters.is_none()
}

/// Load an explicit trust bundle without allowing the PEM decoder to skip
/// a certificate whose boundary another SDK could recognize.
pub fn trust_file(
    path: &Path,
    required: bool,
) -> Result<(RootCertStore, Arc<CryptoProvider>, bool), BoxError> {
    let load = || {
        if !path.metadata()?.is_file() {
            return Err("CA file must be a regular file".into());
        }
        let file = File::open(path)?;
        let metadata = file.metadata()?;
        if !metadata.is_file() {
            return Err("CA file must be a regular file".into());
        }
        if metadata.len() > MAX_CA_FILE_BYTES {
            return Err("CA file exceeds the 1 MiB limit".into());
        }
        let mut pem = Vec::new();
        file.take(MAX_CA_FILE_BYTES + 1).read_to_end(&mut pem)?;
        if pem.len() as u64 > MAX_CA_FILE_BYTES {
            return Err("CA file exceeds the 1 MiB limit".into());
        }
        let (mut begin, mut end) = (0, 0);
        for line in pem.split(|&byte| byte == b'\n') {
            let line = line.strip_suffix(b"\r").unwrap_or(line);
            for (marker, count) in [
                (b"-----BEGIN CERTIFICATE-----".as_slice(), &mut begin),
                (b"-----END CERTIFICATE-----".as_slice(), &mut end),
            ] {
                if line.windows(marker.len()).any(|part| part == marker) {
                    if line != marker {
                        return Err("Malformed CA certificate PEM boundary".into());
                    }
                    *count += 1;
                }
            }
        }
        let certs = CertificateDer::pem_slice_iter(&pem).collect::<Result<Vec<_>, _>>()?;
        if begin == 0 || begin != end || begin != certs.len() {
            return Err("Missing or malformed CA certificate PEM block".into());
        }
        trust(certs, required)
    };
    load().map_err(|error| format!("Cannot load CA file {}: {error}", path.display()).into())
}

/// Select strict mode for an ML-DSA trust bundle as well as an explicitly
/// strict server. Mixed trust bundles cannot silently enable fallback.
pub fn trust(
    certificates: Vec<CertificateDer<'static>>,
    required: bool,
) -> Result<(RootCertStore, Arc<CryptoProvider>, bool), BoxError> {
    let mut roots = RootCertStore::empty();
    let mut pq_roots = 0;
    for der in certificates {
        let certificate = Certificate::from_der(der.as_ref())?;
        pq_roots += usize::from(ml_dsa_public(&certificate));
        roots.add(der)?;
    }
    let strict = required || pq_roots != 0;
    if roots.is_empty() || strict && pq_roots != roots.len() {
        return Err("The post-quantum TLS profile requires an ML-DSA-65-only trust bundle".into());
    }
    Ok((roots, provider(strict)?, strict))
}

pub fn require_ml_dsa_chain(chain: &[CertificateDer<'_>]) -> Result<(), BoxError> {
    if chain.is_empty() {
        return Err("Missing TLS certificate chain".into());
    }
    for der in chain {
        let certificate = Certificate::from_der(der.as_ref())?;
        if !ml_dsa_public(&certificate)
            || certificate.signature_algorithm().oid != ML_DSA_65
            || certificate.signature_algorithm().parameters.is_some()
        {
            return Err("The TLS certificate chain must use ML-DSA-65 keys and signatures".into());
        }
    }
    Ok(())
}
