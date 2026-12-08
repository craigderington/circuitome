#include "math_ops.h"

int clamp_value(int v, int lo, int hi) {
    if (v < lo) {
        return lo;
    }
    if (v > hi) {
        return hi;
    }
    return v;
}

int signal_energy(const Signal *s, int gain) {
    int raw = (s->base + s->weight) * gain;
    return clamp_value(raw, 0, 100);
}
