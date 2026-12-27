# google_mlkit_text_recognition compiles against optional non-Latin ML Kit
# recognisers as compileOnly dependencies. The app only uses the bundled Latin
# recogniser, so R8 can ignore the missing optional script classes.
-dontwarn com.google.mlkit.vision.text.chinese.**
-dontwarn com.google.mlkit.vision.text.devanagari.**
-dontwarn com.google.mlkit.vision.text.japanese.**
-dontwarn com.google.mlkit.vision.text.korean.**
