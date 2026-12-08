#ifndef MATH_OPS_H
#define MATH_OPS_H

typedef struct {
    int base;
    int weight;
} Signal;

int signal_energy(const Signal *s, int gain);
int clamp_value(int v, int lo, int hi);

#endif
