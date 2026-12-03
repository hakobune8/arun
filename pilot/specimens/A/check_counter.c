#include "counter.h"
#include <assert.h>

int main(void) {
    Counter counter = counter_new();
    assert(counter.value == 0);
    counter_increment(&counter);
    assert(counter.value == 1);
    counter_increment(&counter);
    assert(counter.value == 2);
    return 0;
}
