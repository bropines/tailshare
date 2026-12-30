// Compare this isolated CPU loop only. No disk, TLS, digest or FFI.
use std::{hint::black_box, time::Instant};
fn cut(b: &[u8], gear: &[u64; 256]) -> usize {
    let mut h = 0u64;
    let mut mask = (1u64 << 21) - 1;
    for (i, &v) in b.iter().enumerate().skip((256 << 10) - 1) {
        if i == 1 << 20 {
            mask = (1 << 19) - 1
        }
        h = h.wrapping_mul(2).wrapping_add(gear[v as usize]);
        if h & mask == 0 {
            return i + 1;
        }
    }
    b.len()
}
fn main() {
    let mut x = 1u64;
    let mut gear = [0; 256];
    for g in &mut gear {
        x = x
            .wrapping_mul(6364136223846793005)
            .wrapping_add(1442695040888963407);
        *g = x
    }
    let mut data = vec![0u8; 4 << 20];
    for v in &mut data {
        x = x
            .wrapping_mul(6364136223846793005)
            .wrapping_add(1442695040888963407);
        *v = (x >> 56) as u8
    }
    let start = Instant::now();
    let mut bytes = 0;
    for _ in 0..500 {
        let mut left = &data[..];
        while !left.is_empty() {
            let n = black_box(cut(black_box(left), black_box(&gear)));
            bytes += n;
            left = &left[n..]
        }
    }
    println!(
        "{} B/pass {:.1} MB/s",
        bytes / 500,
        bytes as f64 / 1e6 / start.elapsed().as_secs_f64()
    );
}
