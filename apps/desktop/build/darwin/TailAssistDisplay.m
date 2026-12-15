// Native display helper. Retains virtual displays until deletion or stdin EOF.
// CGVirtualDisplay is an optional private OS API: availability is probed at
// runtime and failures are reported explicitly instead of creating fake outputs.
#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>
#import <string.h>
#import <unistd.h>

@interface TAVirtualDescriptor : NSObject
@property(nonatomic,copy) NSString *name;
@property(nonatomic) unsigned int maxPixelsWide;
@property(nonatomic) unsigned int maxPixelsHigh;
@property(nonatomic) CGSize sizeInMillimeters;
@property(nonatomic) CGPoint whitePoint;
@property(nonatomic) CGPoint redPrimary;
@property(nonatomic) CGPoint greenPrimary;
@property(nonatomic) CGPoint bluePrimary;
@property(nonatomic) unsigned int vendorID;
@property(nonatomic) unsigned int productID;
@property(nonatomic) unsigned int serialNum;
@property(nonatomic,strong) dispatch_queue_t queue;
@end
@interface TAVirtualMode : NSObject
- (instancetype)initWithWidth:(unsigned int)width height:(unsigned int)height refreshRate:(double)rate;
@end
@interface TAVirtualSettings : NSObject
@property(nonatomic) unsigned int hiDPI;
@property(nonatomic,copy) NSArray *modes;
@end
@interface TAVirtualDisplay : NSObject
- (instancetype)initWithDescriptor:(id)descriptor;
- (BOOL)applySettings:(id)settings;
@property(nonatomic,readonly) unsigned int displayID;
@end

static NSMutableDictionary<NSString *,id> *owned;
static NSDictionary *ModeInfo(CGDisplayModeRef mode) {
 double scale=(double)CGDisplayModeGetPixelWidth(mode)/MAX(1,CGDisplayModeGetWidth(mode));
 if(!isfinite(scale)||scale<=0)scale=1;
 double hz=CGDisplayModeGetRefreshRate(mode);if(!isfinite(hz)||hz<=0)hz=60;
 return @{ @"width":@(CGDisplayModeGetWidth(mode)),@"height":@(CGDisplayModeGetHeight(mode)),@"scale":@(scale),@"refresh_hz":@(hz) };
}
static NSDictionary *DisplayInfo(CGDirectDisplayID display) {
 NSString *key=[NSString stringWithFormat:@"%u",display];
 CGDisplayModeRef current=CGDisplayCopyDisplayMode(display);
 NSMutableArray *modes=[NSMutableArray array];
 CFArrayRef all=CGDisplayCopyAllDisplayModes(display,(__bridge CFDictionaryRef)@{(__bridge NSString *)kCGDisplayShowDuplicateLowResolutionModes:@YES});
 if(all){for(CFIndex i=0;i<CFArrayGetCount(all);i++){
  CGDisplayModeRef mode=(CGDisplayModeRef)CFArrayGetValueAtIndex(all,i);
  if(!CGDisplayModeIsUsableForDesktopGUI(mode))continue;
  NSDictionary *info=ModeInfo(mode);
  if(![modes containsObject:info])[modes addObject:info];
 }CFRelease(all);}
 NSDictionary *result=@{@"id":key,@"name":[NSString stringWithFormat:@"%@ %u",owned[key]?@"TailConnect virtual display":@"Display",display],@"virtual":@((BOOL)(owned[key]!=nil)),@"current":current?ModeInfo(current):@{},@"modes":modes};
 if(current)CGDisplayModeRelease(current);return result;
}
static NSArray *Displays(void){
 uint32_t count=0;CGError err=CGGetOnlineDisplayList(0,NULL,&count);if(err!=kCGErrorSuccess||count==0||count>128)return @[];
 CGDirectDisplayID *ids=calloc(count,sizeof(CGDirectDisplayID));if(!ids)return @[];
 err=CGGetOnlineDisplayList(count,ids,&count);NSMutableArray *results=[NSMutableArray array];
 if(err==kCGErrorSuccess){for(uint32_t i=0;i<count;i++){[results addObject:DisplayInfo(ids[i])];}}
 free(ids);return results;
}
static BOOL Available(void){return NSClassFromString(@"CGVirtualDisplayDescriptor")&&NSClassFromString(@"CGVirtualDisplay")&&NSClassFromString(@"CGVirtualDisplayMode")&&NSClassFromString(@"CGVirtualDisplaySettings");}
static BOOL ModeIs(CGDisplayModeRef mode,NSUInteger w,NSUInteger h,NSUInteger scale,double hz) {
 if(!mode)return NO;NSDictionary *info=ModeInfo(mode);
 return [info[@"width"] unsignedIntegerValue]==w&&[info[@"height"] unsignedIntegerValue]==h&&fabs([info[@"scale"] doubleValue]-scale)<0.01&&fabs([info[@"refresh_hz"] doubleValue]-hz)<0.1;
}
static NSString *ActivateMode(CGDirectDisplayID display,NSUInteger w,NSUInteger h,NSUInteger scale,double hz) {
 CFArrayRef all=CGDisplayCopyAllDisplayModes(display,(__bridge CFDictionaryRef)@{(__bridge NSString *)kCGDisplayShowDuplicateLowResolutionModes:@YES});
 if(!all)return @"Display was not found.";
 CGDisplayModeRef match=NULL;
 for(CFIndex i=0;i<CFArrayGetCount(all);i++){
  CGDisplayModeRef candidate=(CGDisplayModeRef)CFArrayGetValueAtIndex(all,i);
  if(!CGDisplayModeIsUsableForDesktopGUI(candidate))continue;
  if(ModeIs(candidate,w,h,scale,hz)){match=candidate;break;}
 }
 if(!match){CFRelease(all);return @"Requested mode is not advertised by this display.";}
 CGError err=CGDisplaySetDisplayMode(display,match,NULL);CFRelease(all);
 if(err!=kCGErrorSuccess)return [NSString stringWithFormat:@"macOS rejected display mode (%d).",err];
 for(int attempt=0;attempt<20;attempt++){
  CFRunLoopRunInMode(kCFRunLoopDefaultMode,0.01,false);usleep(100000);
  CGDisplayModeRef active=CGDisplayCopyDisplayMode(display);BOOL matched=ModeIs(active,w,h,scale,hz);if(active)CGDisplayModeRelease(active);
  if(matched)return nil;
 }
 return @"WindowServer did not activate the requested display mode.";
}
static NSString *HandleDisplayRequest(NSDictionary *request,id *data) {
 NSString *action=request[@"action"];NSString *key=request[@"id"];
 if([action isEqual:@"status"]){
  *data=@{@"backend":@"coregraphics",@"can_create":@(Available()),@"can_set_mode":@YES,@"hint":Available()?@"Virtual displays last while TailConnect is running. macOS private display APIs may vary between OS versions.":@"Virtual display APIs are unavailable on this macOS version.",@"displays":Displays()};return nil;
 }
 if([action isEqual:@"remove"]){if(!owned[key])return @"Only virtual displays created by this TailConnect process can be removed.";[owned removeObjectForKey:key];*data=@{};return nil;}
 NSDictionary *mode=request[@"mode"];
 if(![mode isKindOfClass:[NSDictionary class]])return @"Invalid display mode.";
 NSUInteger w=[mode[@"width"] unsignedIntegerValue],h=[mode[@"height"] unsignedIntegerValue];
 double scaleVal=[mode[@"scale"] doubleValue],hz=[mode[@"refresh_hz"] doubleValue];
 if(w<320||h<200||w>8192||h>8192||!isfinite(scaleVal)||(scaleVal!=1.0&&scaleVal!=2.0)||!isfinite(hz)||hz<24||hz>240)return @"Invalid display mode.";
 NSUInteger scale=(NSUInteger)scaleVal;
 if(w*scale>8192||h*scale>8192)return @"Invalid display mode.";
 if([action isEqual:@"create"]){
  if(!Available())return @"Virtual display APIs are unavailable on this macOS version.";
  if(owned.count>=4)return @"At most four TailConnect virtual displays may be active.";
  TAVirtualDescriptor *desc=(id)[[NSClassFromString(@"CGVirtualDisplayDescriptor") alloc] init];
  desc.name=@"TailConnect Virtual Display";desc.maxPixelsWide=(unsigned int)(w*scale);desc.maxPixelsHigh=(unsigned int)(h*scale);
  desc.sizeInMillimeters=CGSizeMake(w*25.4/110.0,h*25.4/110.0);
  desc.whitePoint=CGPointMake(0.3127,0.3290);desc.redPrimary=CGPointMake(0.64,0.33);desc.greenPrimary=CGPointMake(0.30,0.60);desc.bluePrimary=CGPointMake(0.15,0.06);
  desc.vendorID=0x5441;desc.productID=arc4random_uniform(65534)+1;desc.serialNum=arc4random_uniform(UINT32_MAX-1)+1;
  desc.queue=dispatch_get_global_queue(QOS_CLASS_USER_INITIATED,0);
  TAVirtualDisplay *display=(id)[[NSClassFromString(@"CGVirtualDisplay") alloc] initWithDescriptor:desc];
  if(!display)return @"macOS refused to create a virtual display. Check the active console session.";
  TAVirtualMode *nativeMode=(id)[[NSClassFromString(@"CGVirtualDisplayMode") alloc] initWithWidth:(unsigned int)w height:(unsigned int)h refreshRate:hz];
  TAVirtualSettings *settings=(id)[[NSClassFromString(@"CGVirtualDisplaySettings") alloc] init];settings.hiDPI=scale==2;settings.modes=@[nativeMode];
  if(![display applySettings:settings])return @"macOS refused the virtual display settings.";
  NSString *newKey=[NSString stringWithFormat:@"%u",display.displayID];owned[newKey]=display;
  // Let WindowServer publish the display before querying its current mode.
  for(int attempt=0;attempt<20;attempt++){
   CFRunLoopRunInMode(kCFRunLoopDefaultMode,0.01,false);usleep(100000);
   CGDisplayModeRef active=CGDisplayCopyDisplayMode(display.displayID);if(active){CGDisplayModeRelease(active);break;}
  }
  CGDisplayModeRef active=CGDisplayCopyDisplayMode(display.displayID);
  if(!active){[owned removeObjectForKey:newKey];return @"WindowServer did not activate the virtual display.";}
  BOOL desired=ModeIs(active,w,h,scale,hz);CGDisplayModeRelease(active);
  if(!desired){NSString *error=ActivateMode(display.displayID,w,h,scale,hz);if(error){[owned removeObjectForKey:newKey];return error;}}
  // Never identify a mirrored output as a private recovery target. Pin the
  // serial here so a reused WindowServer number cannot pass verification.
  NSMutableDictionary *info=[DisplayInfo(display.displayID) mutableCopy];
  uint32_t serial=CGDisplaySerialNumber(display.displayID);
  if(serial && !CGDisplayIsInMirrorSet(display.displayID))
   info[@"capture_id"]=[NSString stringWithFormat:@"cg-%u-%u",display.displayID,serial];
  *data=info;return nil;
 }
 if([action isEqual:@"mode"]){
  NSScanner *scanner=[NSScanner scannerWithString:key?:@""];unsigned long long raw=0;
  if(![scanner scanUnsignedLongLong:&raw]||!scanner.isAtEnd||raw>UINT32_MAX)return @"Invalid display ID.";
  CGDirectDisplayID display=(CGDirectDisplayID)raw;
  NSString *error=ActivateMode(display,w,h,scale,hz);if(error)return error;
  *data=@{};return nil;
 }
 return @"Unknown display action.";
}
int main(void){@autoreleasepool {
 owned=[NSMutableDictionary dictionary];
 // WindowServer display callbacks require a live main run loop even while
 // the control client is idle. Read commands serially on a worker so stdin
 // never blocks delivery of display creation/removal notifications.
 CFRunLoopRef mainLoop=CFRunLoopGetCurrent();
 NSPort *keepAlive=[NSMachPort port];
 [[NSRunLoop currentRunLoop] addPort:keepAlive forMode:NSDefaultRunLoopMode];
 dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED,0),^{@autoreleasepool {
  char *line=NULL;size_t capacity=0;
  while(getline(&line,&capacity,stdin)>=0){@autoreleasepool {
   id data=@{};NSString *error=nil;
   @try {
    NSString *lineStr=[NSString stringWithUTF8String:line];
    NSData *input=lineStr?[lineStr dataUsingEncoding:NSUTF8StringEncoding]:nil;
    id request=input?[NSJSONSerialization JSONObjectWithData:input options:0 error:nil]:nil;
    for(int attempt=0;attempt<2;attempt++){
     error=[request isKindOfClass:[NSDictionary class]]?HandleDisplayRequest(request,&data):@"Invalid request.";
     if(![error isEqual:@"WindowServer did not activate the virtual display."])break;
     // WindowServer can still be retiring a recently removed virtual output.
     // A failed creation released its own object, so one bounded retry is safe.
     if(attempt==0)usleep(250000);
    }
   }
   @catch(NSException *exception){error=[NSString stringWithFormat:@"Native display API failed: %@",exception.reason];}
   NSData *json=nil;
   @try {
    NSDictionary *reply=error?@{@"error":error}:@{@"data":data?:@{}};
    json=[NSJSONSerialization dataWithJSONObject:reply options:0 error:nil];
   }
   @catch(NSException *exception){
    json=[NSJSONSerialization dataWithJSONObject:@{@"error":@"Failed to serialize display response."} options:0 error:nil];
   }
   if(!json){
    const char *fallback="{\"error\":\"Failed to serialize display response.\"}\n";
    fwrite(fallback,1,strlen(fallback),stdout);fflush(stdout);
    continue;
   }
   fwrite(json.bytes,1,json.length,stdout);fputc('\n',stdout);fflush(stdout);
  }}
  free(line);[owned removeAllObjects];CFRunLoopStop(mainLoop);CFRunLoopWakeUp(mainLoop);
 }});
 CFRunLoopRun();return 0;
}}
