#include "counter.h"
#include <limits.h>

Counter counter_new(void) { return (Counter){ .value = 0 }; }
void counter_increment(Counter *counter) {
    if (counter->value < UINT_MAX) counter->value++;
}
