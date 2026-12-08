#include <stdio.h>
#include "math_ops.h"

static int run_pipeline(int count) {
    int acc = 0;
    for (int i = 0; i < count; i++) {
        Signal s = { .base = i, .weight = 2 };
        acc += signal_energy(&s, 3);
    }
    return acc;
}

int main(void) {
    int result = run_pipeline(5);
    printf("%d\n", result);
    return 0;
}
