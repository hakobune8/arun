# Pilot Counter

Build on the assigned macOS worker with `./build.sh OUTPUT_DIRECTORY` using a fresh output directory. The result is `OUTPUT_DIRECTORY/PilotCounter.app`. Run the UI-independent checks with `./test-common.sh`.

From a clean graphical session, launch the application. Within 30 seconds it must show a window titled **Pilot Counter** with **Count 0**. One press of **Increment** must change the visible count to **Count 1**. The application must exit successfully when the user quits it.
