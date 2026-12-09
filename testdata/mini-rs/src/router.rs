pub trait Scorer {
    fn score(&self, weight: i32) -> i32;
}

pub enum Priority {
    Low,
    High,
}

pub struct Router {
    scale: i32,
}

impl Router {
    pub fn new(scale: i32) -> Self {
        Self { scale }
    }

    pub fn scaled(&self, weight: i32) -> i32 {
        if self.scale <= 0 {
            return weight;
        }
        weight * self.scale
    }
}

impl Scorer for Router {
    fn score(&self, weight: i32) -> i32 {
        match weight {
            w if w <= 0 => 0,
            w => normalize(self.scaled(w)),
        }
    }
}

pub fn normalize(value: i32) -> i32 {
    if value < 0 || value > 100 {
        return 100;
    }
    value
}
