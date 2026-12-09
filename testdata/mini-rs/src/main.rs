mod router;

use router::{Router, Scorer};

pub fn dispatch_all(weights: &[i32]) -> i32 {
    let router = Router::new(4);
    let mut total = 0;
    for &w in weights {
        if w > 0 {
            total += router.score(w);
        }
    }
    router::normalize(total)
}

fn main() {
    let _ = dispatch_all(&[5, 12, -1]);
}
