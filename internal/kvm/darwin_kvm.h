#ifndef DESKLINK_DARWIN_KVM_H
#define DESKLINK_DARWIN_KVM_H

typedef struct {
	int id;
	int isMain;
	double x;
	double y;
	double w;
	double h;
} dl_display_t;

int darwinStartTap(void);
void darwinStopTap(void);
int darwinIsTrusted(int promptUser);
int darwinIsTapActive(void);
void darwinEnterRemote(void);
void darwinLeaveRemote(double hostX, double hostY);
void darwinVirtualBounds(double *outX, double *outY, double *outW, double *outH);
int darwinGetDisplays(dl_display_t *out, int maxCount);
long darwinPasteboardSeq(void);
char *darwinGetPasteboardText(void);
void darwinSetPasteboardText(const char *utf8);
char *darwinGetPasteboardFiles(const char *stageDir);
void darwinSetPasteboardFiles(const char *newlinePaths);
int darwinConsumeWindowDragHandoff(double seamX, double seamY);
void darwinInjectMouseAbs(double x, double y);

#endif
